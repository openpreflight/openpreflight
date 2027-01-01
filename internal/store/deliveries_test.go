// SPDX-License-Identifier: Apache-2.0

package store

import (
	"fmt"
	"testing"
)

func TestTrimDeliveriesKeepsTheNewest(t *testing.T) {
	st := newTestStore(t)
	// Straight SQL: the point is the count, not 2000 inserts through the API.
	if _, err := st.DB().Exec(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i < ?)
		INSERT INTO deliveries (delivery_id, github_app_id, event, received_at)
		SELECT 'd-' || i, 1, 'ping', printf('2026-01-01T00:%02d:%02d.000000000Z', i/60, i%60) FROM n`, maxDeliveries+3); err != nil {
		t.Fatal(err)
	}
	if err := st.TrimDeliveries(); err != nil {
		t.Fatal(err)
	}
	var n int
	st.DB().QueryRow(`SELECT count(*) FROM deliveries`).Scan(&n)
	if n != maxDeliveries {
		t.Fatalf("%d deliveries left, want %d", n, maxDeliveries)
	}
	list, err := st.ListDeliveries("", "", 1)
	if err != nil || len(list) != 1 || list[0].ID != fmt.Sprintf("d-%d", maxDeliveries+3) {
		t.Fatalf("newest delivery: %+v %v", list, err)
	}
}
