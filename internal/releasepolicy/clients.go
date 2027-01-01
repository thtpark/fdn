package releasepolicy

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"
)

// ClientScope is entirely repository-owned. A client can be any consumer of
// this product, including a service that another project maintains.
type ClientScope struct {
	Clients   []string `json:"clients"`
	Directory string   `json:"directory"`
}

type ClientAssessment struct {
	Source  string         `json:"-"`
	Product string         `json:"product"`
	Version string         `json:"version"`
	Changes []ClientChange `json:"changes"`
}

type ClientChange struct {
	ID      string         `json:"id"`
	Summary string         `json:"summary"`
	Clients []ClientImpact `json:"clients"`
}

type ClientImpact struct {
	Client   string `json:"client"`
	Status   string `json:"status"`
	Evidence string `json:"evidence"`
	NextStep string `json:"next_step,omitempty"`
}

const maxAssessmentBytes = 64 << 10

func (s ClientScope) validate() error {
	if !validPath(s.Directory) || len(s.Clients) == 0 || len(s.Clients) > 32 {
		return errors.New("client compatibility requires a relative directory and 1 to 32 client IDs")
	}
	seen := map[string]bool{}
	for _, id := range s.Clients {
		key := strings.ToLower(id)
		if !slug.MatchString(id) || seen[key] {
			return errors.New("invalid or duplicate client ID")
		}
		seen[key] = true
	}
	return nil
}

// One exact file keeps both local and pinned-source checks independent of
// the number of previous releases. Never fall back to a different version.
func (s ClientScope) assess(read Reader, product, version string) (*ClientAssessment, error) {
	file := s.Directory + "/" + version + ".json"
	if !validPath(file) {
		return nil, errors.New("invalid client assessment path")
	}
	data, err := read(file, maxAssessmentBytes)
	if err != nil {
		return nil, fmt.Errorf("read client assessment %s: %w", file, err)
	}
	var assessment ClientAssessment
	if len(data) > maxAssessmentBytes || decode(data, &assessment) != nil {
		return nil, fmt.Errorf("invalid client assessment in %s", file)
	}
	if assessment.Product != product || assessment.Version != version {
		return nil, fmt.Errorf("client assessment must match product %s and version %s", product, version)
	}
	if len(assessment.Changes) == 0 || len(assessment.Changes) > 64 {
		return nil, errors.New("client assessment requires 1 to 64 changes")
	}
	seen := map[string]bool{}
	for _, change := range assessment.Changes {
		key := strings.ToLower(change.ID)
		if !slug.MatchString(change.ID) || seen[key] || !description(change.Summary) {
			return nil, errors.New("each assessed change needs a unique ID and a meaningful summary")
		}
		seen[key] = true
		if err := s.checkChange(change); err != nil {
			return nil, fmt.Errorf("client assessment for %s: %w", change.ID, err)
		}
	}
	assessment.Source = file
	return &assessment, nil
}

func (s ClientScope) checkChange(change ClientChange) error {
	seen := map[string]bool{}
	for _, impact := range change.Clients {
		if !slices.Contains(s.Clients, impact.Client) || seen[impact.Client] {
			return errors.New("undeclared or duplicate client")
		}
		seen[impact.Client] = true
		switch impact.Status {
		case "supported", "excluded", "gap":
		default:
			return fmt.Errorf("classify %s as supported, excluded or gap", impact.Client)
		}
		if !description(impact.Evidence) {
			return fmt.Errorf("supply evidence or a scope explanation for %s", impact.Client)
		}
		if (impact.Status == "gap" || impact.NextStep != "") && !description(impact.NextStep) {
			return fmt.Errorf("supply an actionable next_step for %s", impact.Client)
		}
	}
	for _, client := range s.Clients {
		if !seen[client] {
			return fmt.Errorf("missing assessment for %s", client)
		}
	}
	return nil
}

func description(text string) bool {
	return len(text) <= 1024 && meaningful(text) && strings.IndexFunc(text, unicode.IsControl) == -1
}
