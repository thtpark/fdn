package domain

import (
	"encoding/json"
	"fmt"
	"testing"
)

func TestPriorityNamesPreserveEveryNumericRank(t *testing.T) {
	for i, label := range []string{"P1", "P2", "P3", "P4"} {
		want := 4 - i
		for _, raw := range []string{fmt.Sprintf("%q", label), fmt.Sprint(want)} {
			var rank PriorityRank
			if err := json.Unmarshal([]byte(raw), &rank); err != nil || int(rank) != want || rank.Label() != label || rank.Level() != i+1 {
				t.Fatalf("decode %s: rank=%v level=%v err=%v", raw, rank, rank.Level(), err)
			}
			encoded, err := json.Marshal(rank)
			if err != nil || string(encoded) != fmt.Sprint(want) {
				t.Fatal("changed retained rank", string(encoded), err)
			}
		}
	}
	for _, invalid := range []string{`"P0"`, `"P5"`, `"1"`, `"P01"`, `1.5`, `-1`, `5`, `true`, `{}`} {
		var rank PriorityRank
		if err := json.Unmarshal([]byte(invalid), &rank); err == nil {
			t.Fatalf("accepted %s", invalid)
		}
	}
	if PriorityRank(DefaultTaskRank).Label() != "P3" || PriorityRank(0).Label() != "" || PriorityRank(5).Label() != "" {
		t.Fatal("incorrect default or unknown priority label")
	}
}
