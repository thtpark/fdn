package work

import (
	"encoding/json"
	strictjson "encoding/json/v2"
	"errors"
	"slices"
	"strings"

	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/integrations"
)

type readerItem struct {
	PublicID string `json:"public_id"`
	Revision string `json:"revision"`
	Summary  string `json:"summary,omitempty"`
}

var invalidItems = errors.New("A reader returned an incomplete or invalid items-v1 observation. Check its format, item count and unique public identifiers.")

// Only a local binding may opt in. Text readers (even JSON-producing ones)
// retain their original single-finding behavior and digest. A mixed selection
// stays aggregate so a text reader cannot be lost behind an empty item set.
func readerObservation(scope string, grants []config.ResponsibilityTool, results []readerResult) (integrations.Observation, error) {
	if len(results) == 0 {
		return integrations.Observation{}, invalidItems
	}
	normalized := slices.Clone(results)
	var obs integrations.Observation
	seen := make(map[string]bool)
	aggregate := false
	for i, result := range results {
		idx := slices.IndexFunc(grants, func(t config.ResponsibilityTool) bool { return t.Name == result.Name })
		if idx < 0 {
			return integrations.Observation{}, invalidItems
		}
		if grants[idx].Format == "" {
			aggregate = true
			continue
		}
		var batch struct {
			Items []readerItem `json:"items"`
		}
		// The strict decoder rejects duplicate keys and case aliases. A
		// second "items" field must never replace a finding with an empty list.
		if grants[idx].Format != config.ObservationItemsV1 || strictjson.Unmarshal([]byte(result.Output), &batch, strictjson.RejectUnknownMembers(true)) != nil || batch.Items == nil || len(seen)+len(batch.Items) > domain.MaxObservationItems {
			return integrations.Observation{}, invalidItems
		}
		slices.SortFunc(batch.Items, func(a, b readerItem) int { return strings.Compare(a.PublicID, b.PublicID) })
		// Refreshing notes or changing the interval prompts reassessment,
		// but does not make an unchanged item a new condition.
		binding := grants[idx]
		binding.Description = ""
		identity, _ := json.Marshal(binding)
		for _, item := range batch.Items {
			encoded, _ := json.Marshal(item)
			subject, ok := domain.ObservationSubject(item.PublicID, item.Revision, domain.Hash(string(identity)+"/"+string(encoded)))
			if !ok || seen[item.PublicID] {
				return integrations.Observation{}, invalidItems
			}
			seen[item.PublicID] = true
			obs.Subjects = append(obs.Subjects, subject)
		}
		encoded, _ := json.Marshal(batch)
		normalized[i].Output = string(encoded)
	}
	encoded, _ := json.Marshal(normalized)
	obs.Fingerprint = domain.Hash(scope + "/" + string(encoded))
	if aggregate {
		obs.Subjects = nil
	} else if len(obs.Subjects) == 0 {
		obs.EmptySummary = "No outstanding items reported."
	}
	return obs, nil
}
