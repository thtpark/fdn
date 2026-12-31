package history

import (
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/thtpark/fdn/internal/domain"
)

const (
	DefaultLimit   = 50
	MaxLimit       = 100
	MaxPageBytes   = 256 << 10
	maxRecordBytes = 16 << 10
	maxSpan        = 25
	fanout         = 10
)

// Chapter summaries are computed at release time. The indexes are inclusive
// and relative to the particular archive (full or bundled).
type Chapter struct {
	First   int    `json:"first"`
	Last    int    `json:"last"`
	Summary string `json:"summary"`
}

// Levels stores the most detailed chapters first. Wider comparisons
// select precomputed parents, so even a full archive has a short overview.
type Levels [][]Chapter

type Query struct {
	From, To, View, Search, Cursor string
	Limit                          int
}

type Index struct {
	entries   []Entry
	sizes     []int
	groups    Levels
	prior     string
	byVersion map[string]int
	// Ordered postings make prefix, impact and range queries independent
	// of the number of skipped entries. The empty prefix includes all records.
	prefixes map[string][]int
	impacts  []int
	snapshot string
}

func parseVersion(s string) ([3]int, error) {
	var v [3]int
	parts := strings.Split(s, ".")
	if len(parts) != 3 {
		return v, errors.New("invalid release version")
	}
	for i, p := range parts {
		n, err := strconv.ParseUint(p, 10, 31)
		if err != nil || strconv.FormatUint(n, 10) != p {
			return v, errors.New("invalid release version")
		}
		v[i] = int(n)
	}
	return v, nil
}

// New takes ownership of immutable release records and builds one reusable
// index. Acquisition is lazy so ordinary work never has to open an archive.
func New(entries []Entry, groups Levels, prior string) (*Index, error) {
	if len(entries) == 0 {
		return nil, errors.New("empty version archive")
	}
	idx := &Index{entries: entries, groups: groups, prior: prior, byVersion: make(map[string]int, len(entries)), sizes: make([]int, len(entries)), prefixes: map[string][]int{}}
	digest := sha256.New()
	encoder := json.NewEncoder(digest)
	if err := encoder.Encode(prior); err != nil {
		return nil, err
	}
	last := [3]int{-1, 0, 0}
	if prior != "" {
		var err error
		last, err = parseVersion(prior)
		if err != nil {
			return nil, err
		}
	}
	for i, e := range entries {
		ver, err := parseVersion(e.Version)
		if err != nil || slices.Compare(last[:], ver[:]) >= 0 || strings.TrimSpace(e.Summary) == "" || !utf8.ValidString(e.Summary) || len(e.Migrations) > 32 {
			return nil, fmt.Errorf("invalid or unsorted history at %q", e.Version)
		}
		switch e.Status {
		case "source", "unpublished", "tagged", "prepared", "published":
		case "unreleased":
			if i != len(entries)-1 {
				return nil, errors.New("only the final milestone can be unreleased")
			}
		default:
			return nil, fmt.Errorf("unknown status for %s", e.Version)
		}
		for _, note := range e.Migrations {
			if strings.TrimSpace(note) == "" || !utf8.ValidString(note) {
				return nil, fmt.Errorf("invalid upgrade note for %s", e.Version)
			}
		}
		data, err := json.Marshal(e)
		if err != nil || len(data) > maxRecordBytes {
			return nil, fmt.Errorf("oversized history record for %s", e.Version)
		}
		digest.Write(data)
		idx.sizes[i] = len(data)
		idx.byVersion[e.Version] = i
		for j := 0; j <= len(e.Version); j++ {
			prefix := e.Version[:j]
			idx.prefixes[prefix] = append(idx.prefixes[prefix], i)
		}
		if len(e.Migrations) > 0 {
			idx.impacts = append(idx.impacts, i)
		}
		last = ver
	}
	if len(groups) == 0 || len(groups[len(groups)-1]) > DefaultLimit {
		return nil, errors.New("missing or unbounded top-level overview")
	}
	for level, spans := range groups {
		first := 0
		for n, g := range spans {
			if g.First != first || g.Last < first || g.Last >= len(entries) || strings.TrimSpace(g.Summary) == "" || len(g.Summary) > 2048 {
				return nil, errors.New("invalid overview chapter")
			}
			if level == 0 {
				if g.Last-first >= maxSpan {
					return nil, errors.New("oversize overview chapter")
				}
			} else {
				children := groups[level-1]
				if n*fanout >= len(children) || g.Last != children[min((n+1)*fanout, len(children))-1].Last {
					return nil, errors.New("invalid parent chapter")
				}
			}
			first = g.Last + 1
		}
		if first != len(entries) {
			return nil, errors.New("incomplete overview chapters")
		}
	}
	if err := encoder.Encode(groups); err != nil {
		return nil, err
	}
	idx.snapshot = fmt.Sprintf("%x", digest.Sum(nil))
	return idx, nil
}

// Chapters builds bounded groups within a release family. A reviewed
// description can replace the automatic highlights for an exact span.
func Chapters(entries []Entry, descriptions map[[2]string]string) Levels {
	var groups []Chapter
	for lo := 0; lo < len(entries); {
		version := entries[lo].Version
		majorMinor := version[:strings.LastIndexByte(version, '.')+1]
		hi := lo + 1
		for hi < len(entries) && hi-lo < maxSpan && strings.HasPrefix(entries[hi].Version, majorMinor) {
			if descriptions[[2]string{entries[lo].Version, entries[hi-1].Version}] != "" {
				break
			}
			hi++
		}
		summary := descriptions[[2]string{entries[lo].Version, entries[hi-1].Version}]
		if summary == "" {
			summary = highlights(entries[lo:hi])
		}
		groups = append(groups, Chapter{lo, hi - 1, summary})
		lo = hi
	}
	levels := Levels{groups}
	for len(groups) > DefaultLimit {
		var parents []Chapter
		for start := 0; start < len(groups); start += fanout {
			lo := groups[start].First
			hi := groups[min(start+fanout, len(groups))-1].Last
			text := descriptions[[2]string{entries[lo].Version, entries[hi].Version}]
			if text == "" {
				text = highlights(entries[lo : hi+1])
			}
			parents = append(parents, Chapter{lo, hi, text})
		}
		levels = append(levels, parents)
		groups = parents
	}
	return levels
}

func (idx *Index) overviewRange(lo, hi int) ([]Chapter, int, int) {
	if lo == hi {
		return nil, 0, 0
	}
	for _, groups := range idx.groups {
		first := sort.Search(len(groups), func(i int) bool { return groups[i].Last >= lo })
		end := sort.Search(len(groups), func(i int) bool { return groups[i].First >= hi })
		if end-first <= DefaultLimit {
			return groups, first, end
		}
	}
	panic("unbounded top-level history overview")
}

// Only use text from the exact requested range for clipped boundary groups.
func highlights(rows []Entry) string {
	last := len(rows) - 1
	text := rows[0].Summary
	// Preserve every change on small comparisons. For broad comparisons the
	// overview stays short and the impact view carries every migration note.
	if last > 0 && last < 5 {
		for _, entry := range rows[1:] {
			text += " " + entry.Summary
		}
	} else if last >= 5 {
		text += " " + rows[last].Summary
	}
	if len(text) > 1800 {
		end := 1800
		for !utf8.RuneStart(text[end]) {
			end--
		}
		text = text[:end] + "…"
	}
	return text
}

func (idx *Index) overview(group Chapter, lo, hi int) Entry {
	start, end := max(lo, group.First), min(hi-1, group.Last)
	text := group.Summary
	if start != group.First || end != group.Last {
		text = highlights(idx.entries[start : end+1])
	}
	if start != end {
		text = idx.entries[start].Version + " – " + idx.entries[end].Version + ". " + text
		if end-start+1 > maxSpan {
			count := sort.SearchInts(idx.impacts, end+1) - sort.SearchInts(idx.impacts, start)
			text += fmt.Sprintf(" Across these %d versions, %d have upgrade notes.", end-start+1, count)
		}
	}
	return Entry{Version: idx.entries[end].Version, Status: "milestone", Summary: text}
}

func (idx *Index) Page(q Query) (domain.HistoryPage, error) {
	var empty domain.HistoryPage
	if q.Limit == 0 {
		q.Limit = DefaultLimit
	}
	if q.Limit < 1 || q.Limit > MaxLimit || len(q.Cursor) > 512 || len(q.From) > 64 || len(q.To) > 64 || len(q.Search) > 64 {
		return empty, errors.New("history accepts 1 to 100 items and bounded version parameters")
	}
	lo, hi, err := idx.bounds(q.From, q.To)
	if err != nil {
		return empty, err
	}
	q.View = cmp.Or(q.View, "releases")
	if q.Search == "v" {
		return empty, errors.New("missing version prefix")
	}
	q.Search = strings.TrimPrefix(q.Search, "v")
	if q.Search != "" && (q.View != "releases" || strings.Trim(q.Search, "0123456789.") != "" || strings.Contains(q.Search, "..") || strings.HasPrefix(q.Search, ".") || strings.Count(q.Search, ".") > 2) {
		return empty, errors.New("search requires a numeric version prefix in releases")
	}
	page := domain.HistoryPage{From: normalize(q.From), To: idx.entries[hi-1].Version, View: q.View, Earliest: idx.entries[0].Version, Latest: idx.entries[len(idx.entries)-1].Version, Partial: idx.prior != ""}
	var ids []int
	var groups []Chapter
	var first, end int
	unit := "versions"
	switch q.View {
	case "overview":
		unit = "milestones"
		groups, first, end = idx.overviewRange(lo, hi)
	case "releases", "impact":
		ids = idx.prefixes[q.Search]
		if q.View == "impact" {
			ids = idx.impacts
			unit = "versions with upgrade guidance"
		}
		first = sort.SearchInts(ids, lo)
		end = sort.SearchInts(ids, hi)
	default:
		return empty, errors.New("history view must be releases, overview or impact")
	}
	page.Total = end - first
	page.Entries = make([]Entry, 0, min(q.Limit, page.Total))
	// The archive is immutable in a running build. Bind positions to its
	// content and normalized filters. A changed snapshot requires a fresh read.
	cursor := func(position int) string {
		key := fmt.Sprintf("%s/%s/%s/%s/%s/%d", idx.snapshot, page.From, page.To, q.View, q.Search, position)
		return fmt.Sprintf("h1.%d.%s", position, domain.Hash(key))
	}
	if q.Cursor != "" {
		parts := strings.Split(q.Cursor, ".")
		if len(parts) != 3 {
			return empty, errors.New("malformed history cursor")
		}
		pos, err := strconv.Atoi(parts[1])
		if err != nil || pos <= first || pos >= end || q.Cursor != cursor(pos) {
			return empty, errors.New("history cursor expired or filters changed, restart the comparison")
		}
		end = pos
	}
	// Reserve space for bounds, summary, snapshot cursor and JSON punctuation.
	used := 2048
	for end > first && len(page.Entries) < q.Limit {
		var e Entry
		var size int
		if q.View == "overview" {
			e = idx.overview(groups[end-1], lo, hi)
			data, _ := json.Marshal(e)
			size = len(data)
		} else {
			i := ids[end-1]
			e = idx.entries[i]
			size = idx.sizes[i]
		}
		if used+size+1 > MaxPageBytes {
			break
		}
		used += size + 1
		page.Entries = append(page.Entries, clone(e))
		end--
	}
	if end > first {
		page.NextCursor = cursor(end)
	}
	impactCount := sort.SearchInts(idx.impacts, hi) - sort.SearchInts(idx.impacts, lo)
	if page.Total == 1 {
		unit = strings.Replace(unit, "versions", "version", 1)
		unit = strings.Replace(unit, "milestones", "milestone", 1)
	}
	page.Summary = fmt.Sprintf("%d %s through %s.", page.Total, unit, page.To)
	if q.View == "releases" && q.Search == "" {
		if impactCount == 1 {
			page.Summary += " 1 includes upgrade guidance."
		} else {
			page.Summary += fmt.Sprintf(" %d include upgrade guidance.", impactCount)
		}
	}
	if lo == hi {
		page.Summary = "No changes. Both versions are " + page.To + "."
	}
	return page, nil
}
