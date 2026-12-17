package playeripc

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestQueueOrderNavigation(t *testing.T) {
	t.Parallel()
	var q QueueOrder
	q.Reorder(4, 2, false)
	if !slices.Equal(q.Order, []int{0, 1, 2, 3}) {
		t.Fatalf("order = %v", q.Order)
	}
	if q.IndexOf(2) != 2 || q.Step(3, 1) != -1 || q.Step(0, -1) != -1 {
		t.Fatalf("boundary step failed")
	}
	q.Repeat = RepeatAll
	if q.Step(3, 1) != 0 || q.Step(0, -1) != 3 || q.AutoNext(3) != 0 {
		t.Fatalf("repeat all failed")
	}
	q.Repeat = RepeatOne
	if q.AutoNext(2) != 2 || q.Step(2, 1) != 3 {
		t.Fatalf("repeat one should repeat auto-next without trapping manual skip")
	}
	q.Repeat = RepeatOff
	q.Reorder(4, 2, true)
	if len(q.Order) != 4 || q.Order[0] != 2 || q.IndexOf(2) != 0 {
		t.Fatalf("shuffle must pin current occurrence at 0: %v", q.Order)
	}
	sorted := slices.Clone(q.Order)
	slices.Sort(sorted)
	if !slices.Equal(sorted, []int{0, 1, 2, 3}) {
		t.Fatalf("shuffle lost occurrences: %v", q.Order)
	}
}

func TestOriginNeverSerializesAcrossPlayerIPC(t *testing.T) {
	t.Parallel()
	origin := Origin{Kind: "playlist", ID: "p.1", CatalogID: "pl.2", Version: "v1"}
	rawStart, err := json.Marshal(Start{IDs: []string{"101"}, Origin: origin})
	if err != nil {
		t.Fatal(err)
	}
	rawAct, err := json.Marshal(Activity{Kind: "start", ID: "101", Origin: origin})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{string(rawStart), string(rawAct)} {
		if strings.Contains(s, "Origin") || strings.Contains(s, "p.1") || strings.Contains(s, "pl.2") {
			t.Fatalf("origin leaked onto playeripc wire: %s", s)
		}
	}
}
