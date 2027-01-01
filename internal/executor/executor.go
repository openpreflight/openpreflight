// SPDX-License-Identifier: Apache-2.0

// Package executor runs pipeline steps as local processes or as `docker run`.
package executor

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"time"
)

// Step is one shell command to run in the checkout.
type Step struct {
	Name    string
	Command string
	Dir     string
	// Env is the complete environment for the step. Callers build it from
	// scratch; nothing from the server process leaks in except what BaseEnv
	// deliberately keeps.
	Env []string
	// Secrets are NAME=value too, kept apart so that the Docker executor can
	// keep the values off a command line.
	Secrets []string
	// Cache is a directory that outlives the job, or "". The package managers
	// are pointed at it.
	Cache string
}

// cacheEnv points the package managers at a cache directory. Only downloads and
// Go's build cache, which these tools verify and share between processes
// themselves. CI_CACHE_DIR is for anything else a pipeline wants to keep.
func cacheEnv(dir string) []string {
	return []string{
		"CI_CACHE_DIR=" + dir,
		"XDG_CACHE_HOME=" + dir,
		"npm_config_cache=" + dir + "/npm",
		"YARN_CACHE_FOLDER=" + dir + "/yarn",
		"PIP_CACHE_DIR=" + dir + "/pip",
		"GOMODCACHE=" + dir + "/go-mod",
		"GOCACHE=" + dir + "/go-build",
	}
}

// Result is the outcome of one step.
type Result struct {
	Name     string        `json:"name"`
	Command  string        `json:"command,omitempty"`
	Skipped  bool          `json:"skipped,omitempty"`
	ExitCode int           `json:"exit_code"`
	Duration time.Duration `json:"duration_ns"`
	Err      string        `json:"error,omitempty"`
	TimedOut bool          `json:"timed_out,omitempty"`
}

// OK reports whether the step passed (or was skipped, which is not a failure).
func (r Result) OK() bool { return r.Skipped || (r.ExitCode == 0 && r.Err == "") }

// Mark is the one-character outcome the Check Run summary and the run page both
// print. One definition, because a reader comparing the two reads them as the
// same alphabet.
func (r Result) Mark() string {
	switch {
	case r.Skipped:
		return "–"
	case r.OK():
		return "✓"
	default:
		return "✗"
	}
}

// Executor runs steps. Process is the default; Docker is used when the plan
// names a runtime image or the job is a fork PR.
type Executor interface {
	Run(ctx context.Context, step Step, out io.Writer) Result
}

// Process runs steps as child processes of this server.
type Process struct{}

// outputGrace is how long a step's output stays open after its command ended.
// A process left in the background (`npm start & npm test`) holds the output
// open, and waiting for it would hang the step until the timeout.
const outputGrace = 3 * time.Second

// Run executes one step, killing the whole process group on timeout or cancel so
// a detached `npm test` child cannot outlive the job.
func (Process) Run(ctx context.Context, step Step, out io.Writer) Result {
	res := Result{Name: step.Name, Command: step.Command}
	start := time.Now()

	cmd := exec.Command("/bin/sh", "-c", step.Command)
	cmd.Dir = step.Dir
	cmd.Env = step.Env
	if step.Cache != "" {
		cmd.Env = slices.Concat(cmd.Env, cacheEnv(step.Cache)) // the last value of a name wins
	}
	cmd.Env = slices.Concat(cmd.Env, step.Secrets)
	cmd.Stdout = out
	cmd.Stderr = out
	cmd.Stdin = nil
	// Own process group: killing the negated pid takes the shell and everything
	// it spawned.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = outputGrace

	if err := cmd.Start(); err != nil {
		res.Err = err.Error()
		res.ExitCode = -1
		res.Duration = time.Since(start)
		return res
	}

	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	select {
	case err := <-done:
		res.Duration = time.Since(start)
		if errors.Is(err, exec.ErrWaitDelay) {
			fmt.Fprintf(out, "\nstopped the processes that %s left running in the background\n", step.Name)
			syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			err = nil // the command itself exited with 0
		} else if err != nil {
			// A failed step ends the job, so nothing may outlive it.
			syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		res.ExitCode = exitCode(err)
		if err != nil && res.ExitCode == -1 {
			res.Err = err.Error()
		}
		return res
	case <-ctx.Done():
		killGroup(cmd)
		// Give the tree a moment to die before we stop waiting on it.
		select {
		case <-done:
		case <-time.After(5 * time.Second):
		}
		res.Duration = time.Since(start)
		res.TimedOut = errors.Is(ctx.Err(), context.DeadlineExceeded)
		res.ExitCode = -1
		if res.TimedOut {
			res.Err = "timed out"
		} else {
			res.Err = "cancelled"
		}
		return res
	}
}

func killGroup(cmd *exec.Cmd) {
	if cmd.Process == nil {
		return
	}
	pgid := -cmd.Process.Pid
	syscall.Kill(pgid, syscall.SIGTERM)
	time.Sleep(2 * time.Second)
	syscall.Kill(pgid, syscall.SIGKILL)
}

func exitCode(err error) int {
	if err == nil {
		return 0
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode()
	}
	return -1
}

// BaseEnv builds a job environment from scratch. Secrets held by this process
// (CI_SECRET_KEY, PEMs, webhook secrets, Coolify tokens, installation tokens)
// are never passed to a step, so only an explicit allow-list of host variables
// survives.
func BaseEnv(workdir string, extra map[string]string) []string {
	keep := map[string]bool{"PATH": true, "LANG": true, "LC_ALL": true, "TZ": true, "SSL_CERT_FILE": true, "SSL_CERT_DIR": true}
	env := map[string]string{
		"HOME":                   workdir,
		"TMPDIR":                 workdir + "/.tmp",
		"CI":                     "true",
		"CONTINUOUS_INTEGRATION": "true",
		// npm writes here; without it npm falls back to the server's HOME.
		"npm_config_cache": workdir + "/.npm",
		"PATH":             "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
	}
	for _, kv := range os.Environ() {
		k, v, ok := strings.Cut(kv, "=")
		if ok && keep[k] {
			env[k] = v
		}
	}
	for k, v := range extra {
		env[k] = v
	}
	out := make([]string, 0, len(env))
	for k, v := range env {
		out = append(out, fmt.Sprintf("%s=%s", k, v))
	}
	return out
}
