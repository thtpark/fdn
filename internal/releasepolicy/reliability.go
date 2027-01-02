package releasepolicy

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

// ReliabilityScope opts a product into versioned contracts keyed by its
// existing client assessment. A second, independent inventory could drift.
type ReliabilityScope struct {
	Schema    int    `json:"schema"`
	Directory string `json:"directory"`
}

type ReliabilityAssessment struct {
	Source  string              `json:"-"`
	Schema  int                 `json:"schema"`
	Product string              `json:"product"`
	Version string              `json:"version"`
	Changes []ReliabilityChange `json:"changes"`
}

type ReliabilityChange struct {
	ID           string        `json:"id"`
	Interruption string        `json:"interruption"`
	Replay       string        `json:"replay"`
	Recovery     string        `json:"recovery"`
	ScopeRelease string        `json:"scope_release"`
	Upgrade      string        `json:"upgrade"`
	FailureTests []FailureTest `json:"failure_tests"`
}

// FailureTest identifies test source in the reviewed snapshot. The policy
// checker never executes repository input or accepts self-reported results.
// The product's own acceptance suite must verify that the listed cases pass.
type FailureTest struct {
	Source   string `json:"source"`
	Case     string `json:"case"`
	Fault    string `json:"fault"`
	Expected string `json:"expected"`
}

func (s ReliabilityScope) assess(read Reader, clients *ClientAssessment) (*ReliabilityAssessment, error) {
	if clients == nil || s.Schema != 1 {
		return nil, errors.New("reliability schema 1 requires client coverage")
	}
	file := s.Directory + "/" + clients.Version + ".json"
	if !validPath(file) {
		return nil, errors.New("invalid reliability assessment path")
	}
	data, err := read(file, maxAssessmentBytes)
	if err != nil {
		return nil, fmt.Errorf("read reliability assessment %s: %w", file, err)
	}
	var a ReliabilityAssessment
	if len(data) > maxAssessmentBytes || decode(data, &a) != nil || a.Schema != s.Schema || a.Product != clients.Product || a.Version != clients.Version {
		return nil, fmt.Errorf("invalid reliability assessment in %s for %s, version %s, schema %d", file, clients.Product, clients.Version, s.Schema)
	}
	a.Source = file
	missing := map[string]bool{}
	for _, change := range clients.Changes {
		missing[change.ID] = true
	}
	sources := map[string][]byte{}
	for _, c := range a.Changes {
		if !missing[c.ID] {
			return nil, errors.New("undeclared or duplicate reliability change")
		}
		delete(missing, c.ID)
		if !distinctDescriptions(c.Interruption, c.Replay, c.Recovery, c.ScopeRelease, c.Upgrade) {
			return nil, fmt.Errorf("reliability for %s requires distinct interruption, replay, recovery, scope_release and upgrade guidance", c.ID)
		}
		if len(c.FailureTests) == 0 || len(c.FailureTests) > 8 {
			return nil, fmt.Errorf("reliability for %s requires 1 to 8 failure tests", c.ID)
		}
		seen := map[[2]string]bool{}
		for _, test := range c.FailureTests {
			key := [2]string{test.Source, test.Case}
			if seen[key] || !validPath(test.Source) || !slug.MatchString(test.Case) || !distinctDescriptions(test.Fault, test.Expected) ||
				strings.EqualFold(test.Source, file) || strings.EqualFold(test.Source, clients.Source) || strings.EqualFold(test.Source, Path) {
				return nil, fmt.Errorf("invalid or duplicate failure test for %s", c.ID)
			}
			seen[key] = true
			source, ok := sources[test.Source]
			if !ok {
				const limit = 256 << 10
				if len(sources) >= 64 {
					return nil, errors.New("reliability assessment exceeds 64 test source files")
				}
				source, err = read(test.Source, limit)
				if err != nil || len(source) > limit || !utf8.Valid(source) {
					return nil, fmt.Errorf("unreadable failure test source %s for %s", test.Source, c.ID)
				}
				sources[test.Source] = source
			}
			marker := regexp.MustCompile(`(^|[^[:alnum:]_])` + regexp.QuoteMeta(test.Case) + `($|[^[:alnum:]_])`)
			if !marker.Match(source) {
				return nil, fmt.Errorf("failure test %s missing from %s for %s", test.Case, test.Source, c.ID)
			}
		}
	}
	for _, change := range clients.Changes {
		if missing[change.ID] {
			return nil, fmt.Errorf("missing reliability contract for %s", change.ID)
		}
	}
	return &a, nil
}

func distinctDescriptions(values ...string) bool {
	seen := map[string]bool{}
	for _, value := range values {
		key := strings.Trim(strings.ToLower(strings.Join(strings.Fields(value), " ")), " .-:")
		switch key {
		case "not applicable", "none required", "see above", "as above", "unchanged":
			return false
		}
		if !description(value) || !meaningful(key) || seen[key] {
			return false
		}
		seen[key] = true
	}
	return true
}
