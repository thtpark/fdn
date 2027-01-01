package domain

import (
	"encoding/json"
	"strconv"
)

// Task priority has two representations. Labels are ordered P1 first. The
// existing database, numeric messages, receipts and journals use larger ranks
// first. Keep their bytes and meaning stable, even across a rolling upgrade.
const (
	RankP1          = 4
	RankP2          = 3
	RankP3          = 2
	RankP4          = 1
	DefaultTaskRank = RankP3
)

// PriorityRank accepts named priorities at human and model input boundaries.
// It marshals as the original integer for exact journal and proposal replay.
// The wire DTOs deliberately retain their existing types.
type PriorityRank int

func (rank PriorityRank) Valid() bool { return rank >= RankP4 && rank <= RankP1 }

// Level orders P1 through P4 ascending. Missing or corrupt priorities cannot
// outrank a valid task, including when reading an incomplete old snapshot.
func (rank PriorityRank) Level() int {
	if !rank.Valid() {
		return 5
	}
	return RankP1 + 1 - int(rank)
}

func (rank PriorityRank) Label() string {
	if !rank.Valid() {
		return ""
	}
	return "P" + strconv.Itoa(rank.Level())
}

func (rank *PriorityRank) UnmarshalJSON(data []byte) error {
	if len(data) > 0 && data[0] == '"' {
		var name string
		if err := json.Unmarshal(data, &name); err == nil {
			for r := PriorityRank(RankP1); r >= RankP4; r-- {
				if r.Label() == name {
					*rank = r
					return nil
				}
			}
		}
		return Fail(Invalid, "named priority must be P1, P2, P3 or P4")
	}
	// Preserve zero as the legacy omitted/default sentinel. The receiving
	// command still validates whether omission is allowed.
	var raw int
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	if raw != 0 && !PriorityRank(raw).Valid() {
		return Fail(Invalid, "priority rank must be 1 through 4")
	}
	*rank = PriorityRank(raw)
	return nil
}
