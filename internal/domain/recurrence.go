package domain

import (
	"fmt"
	"slices"
	"strings"
	"time"
	_ "time/tzdata"
)

const (
	CadenceHourly  = "hourly"
	CadenceDaily   = "daily"
	CadenceWeekly  = "weekly"
	CadenceMonthly = "monthly"

	MissedPolicySkip    = "skip"
	MissedPolicyCatchUp = "catch-up"

	EditEffectNextPeriod = "next-period"

	MaxRecurrenceInterval = 366
	MaxCatchUpPeriods     = 32
)

type PublicationPin struct {
	PublicationID string `json:"publication_id"`
	VersionID     string `json:"version_id"`
	Kind          string `json:"kind"`
	Scope         string `json:"scope"`
	TargetID      string `json:"target_id,omitempty"`
	Title         string `json:"title"`
	Revision      int64  `json:"revision"`
	SHA256        string `json:"sha256"`
}

type RecurrenceRule struct {
	Cadence              string `json:"cadence"`
	Interval             int    `json:"interval"`
	Timezone             string `json:"timezone"`
	Hour                 int    `json:"hour"`
	Minute               int    `json:"minute"`
	Weekdays             []int  `json:"weekdays,omitempty"`
	MonthDay             int    `json:"month_day,omitempty"`
	FirstEligibleAt      int64  `json:"first_eligible_at"`
	UntilAt              int64  `json:"until_at,omitempty"`
	MissedPolicy         string `json:"missed_policy"`
	MaxCatchUp           int    `json:"max_catch_up,omitempty"`
	EditEffect           string `json:"edit_effect,omitempty"`
	EffectiveFromAt      int64  `json:"effective_from_at,omitempty"`
	InheritReadiness     bool   `json:"inherit_readiness,omitempty"`
	RequirePriorTerminal bool   `json:"require_prior_terminal,omitempty"`
	Paused               bool   `json:"paused,omitempty"`
	Revision             int64  `json:"revision,omitempty"`
	ReconcileRequired    bool   `json:"reconcile_required,omitempty"`
	RestoredAt           int64  `json:"restored_at,omitempty"`
	ReconciledBy         string `json:"reconciled_by,omitempty"`
	ReconciledAt         int64  `json:"reconciled_at,omitempty"`
}

type PeriodWindow struct {
	PeriodKey   string `json:"period_key"`
	Label       string `json:"label"`
	WindowStart int64  `json:"window_start"`
	WindowEnd   int64  `json:"window_end"`
	DueAt       int64  `json:"due_at"`
}

type TaskOccurrence struct {
	ID                 string `json:"id"`
	ParentID           string `json:"parent_id"`
	PeriodKey          string `json:"period_key"`
	Label              string `json:"label"`
	ChildTaskID        string `json:"child_task_id"`
	Status             string `json:"status,omitempty"`
	SpecGeneration     int64  `json:"spec_generation"`
	ScheduleRevision   int64  `json:"schedule_revision"`
	ProjectEpoch       int64  `json:"project_epoch"`
	AssigneeID         string `json:"assignee_id"`
	WindowStart        int64  `json:"window_start"`
	WindowEnd          int64  `json:"window_end"`
	DueAt              int64  `json:"due_at"`
	GeneratedAt        int64  `json:"generated_at"`
	SchedulingLagSec   int64  `json:"scheduling_lag_seconds"`
	BusyDeferredSec    int64  `json:"busy_deferred_seconds"`
	EligibleLatencySec int64  `json:"eligible_latency_seconds"`
	InheritedReadiness bool   `json:"inherited_readiness"`
	ReconciledReason   string `json:"reconciled_reason,omitempty"`
}

type TaskOccurrenceRequest struct {
	Command
	PeriodKey        string `json:"period_key"`
	SpecGeneration   int64  `json:"spec_generation"`
	ScheduleRevision int64  `json:"schedule_revision"`
	ProjectEpoch     int64  `json:"project_epoch"`
	BusyDeferredSec  int64  `json:"busy_deferred_seconds,omitempty"`
}

type RecurrenceReconcile struct {
	EffectiveFromAt int64    `json:"effective_from_at"`
	SkipPeriodKeys  []string `json:"skip_period_keys,omitempty"`
}

type RecurrenceStatus struct {
	TaskID            string          `json:"task_id"`
	Configured        bool            `json:"configured"`
	Eligible          bool            `json:"eligible"`
	BlockedCode       string          `json:"blocked_code,omitempty"`
	BlockedReason     string          `json:"blocked_reason,omitempty"`
	SpecGeneration    int64           `json:"spec_generation"`
	ScheduleRevision  int64           `json:"schedule_revision"`
	ProjectEpoch      int64           `json:"project_epoch"`
	Policy            ApprovalPolicy  `json:"policy"`
	Rule              *RecurrenceRule `json:"rule,omitempty"`
	ServerObservedAt  int64           `json:"server_observed_at"`
	DuePeriod         *PeriodWindow   `json:"due_period,omitempty"`
	PendingDueCount   int             `json:"pending_due_count"`
	NextPeriod        *PeriodWindow   `json:"next_period,omitempty"`
	NextDueAt         int64           `json:"next_due_at,omitempty"`
	TotalGenerated    int64           `json:"total_generated"`
	LastOccurrence    *TaskOccurrence `json:"last_occurrence,omitempty"`
	LastChildStatus   Status          `json:"last_child_status,omitempty"`
	ReconcileRequired bool            `json:"reconcile_required,omitempty"`
}

func DeterministicOccurrenceID(parentID, periodKey string) string {
	return "occurrence_" + Hash(parentID + "\x00" + periodKey)[:32]
}

func DeterministicChildTaskID(parentID, periodKey string) string {
	return "task_" + Hash("recurring-child\x00" + parentID + "\x00" + periodKey)[:32]
}

func RecurringChildTitle(parentTitle, label string) string {
	suffix := " (" + label + ")"
	if len(parentTitle)+len(suffix) <= 512 {
		return parentTitle + suffix
	}
	budget := 512 - len(suffix)
	if budget < 1 {
		return parentTitle[:min(len(parentTitle), 512)]
	}
	for budget > 0 && (parentTitle[budget]&0xc0) == 0x80 {
		budget--
	}
	return strings.TrimSpace(parentTitle[:budget]) + suffix
}

func LoadRecurrenceLocation(tz string) (*time.Location, error) {
	if err := CheckText(tz, "recurrence timezone", 128, true); err != nil {
		return nil, err
	}
	if strings.EqualFold(tz, "local") || strings.HasPrefix(tz, "/") || strings.Contains(tz, "..") || strings.Contains(tz, `\`) {
		return nil, Fail(Invalid, "recurrence timezone must be an explicit canonical IANA timezone such as UTC or America/Los_Angeles")
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return nil, Fail(Invalid, "unknown IANA recurrence timezone")
	}
	return loc, nil
}

func (r RecurrenceRule) Normalize() (RecurrenceRule, error) {
	out := r
	if out.Interval == 0 {
		out.Interval = 1
	}
	if out.Interval < 1 || out.Interval > MaxRecurrenceInterval {
		return out, Fail(Invalid, "recurrence interval must be between 1 and 366")
	}
	if _, err := LoadRecurrenceLocation(out.Timezone); err != nil {
		return out, err
	}
	if out.Hour < 0 || out.Hour > 23 || out.Minute < 0 || out.Minute > 59 {
		return out, Fail(Invalid, "recurrence hour must be 0-23 and minute 0-59")
	}
	if out.FirstEligibleAt <= 0 {
		return out, Fail(Invalid, "recurrence requires a positive first_eligible_at UTC Unix timestamp")
	}
	if out.UntilAt != 0 && out.UntilAt < out.FirstEligibleAt {
		return out, Fail(Invalid, "recurrence until_at cannot precede first_eligible_at")
	}
	if out.EffectiveFromAt < 0 || (out.UntilAt != 0 && out.EffectiveFromAt > out.UntilAt) {
		return out, Fail(Invalid, "recurrence effective_from_at is invalid")
	}
	if out.MissedPolicy == "" {
		out.MissedPolicy = MissedPolicySkip
	}
	switch out.MissedPolicy {
	case MissedPolicySkip:
		if out.MaxCatchUp != 0 {
			return out, Fail(Invalid, "max_catch_up is only valid when missed_policy is catch-up")
		}
	case MissedPolicyCatchUp:
		if out.MaxCatchUp < 1 || out.MaxCatchUp > MaxCatchUpPeriods {
			return out, Fail(Invalid, "catch-up missed_policy requires max_catch_up between 1 and 32")
		}
	default:
		return out, Fail(Invalid, "recurrence missed_policy must be skip or catch-up")
	}
	if out.EditEffect == "" {
		out.EditEffect = EditEffectNextPeriod
	}
	if out.EditEffect != EditEffectNextPeriod {
		return out, Fail(Invalid, "recurrence edit_effect must be next-period")
	}
	switch out.Cadence {
	case CadenceHourly:
		if out.Hour != 0 || len(out.Weekdays) != 0 || out.MonthDay != 0 {
			return out, Fail(Invalid, "hourly recurrence uses minute and interval without hour, weekdays or month_day")
		}
	case CadenceDaily:
		if len(out.Weekdays) != 0 || out.MonthDay != 0 {
			return out, Fail(Invalid, "daily recurrence cannot specify weekdays or month_day")
		}
	case CadenceWeekly:
		if out.MonthDay != 0 || len(out.Weekdays) == 0 || len(out.Weekdays) > 7 {
			return out, Fail(Invalid, "weekly recurrence requires 1-7 ISO weekdays (1=Monday..7=Sunday) and no month_day")
		}
		days := slices.Clone(out.Weekdays)
		slices.Sort(days)
		days = slices.Compact(days)
		if len(days) != len(out.Weekdays) {
			return out, Fail(Invalid, "weekly recurrence weekdays must not contain duplicates")
		}
		for _, day := range days {
			if day < 1 || day > 7 {
				return out, Fail(Invalid, "weekly recurrence weekdays must be 1 (Monday) through 7 (Sunday)")
			}
		}
		out.Weekdays = days
	case CadenceMonthly:
		if len(out.Weekdays) != 0 || out.MonthDay < 1 || out.MonthDay > 31 {
			return out, Fail(Invalid, "monthly recurrence requires month_day 1-31 and no weekdays")
		}
	default:
		return out, Fail(Invalid, "recurrence cadence must be hourly, daily, weekly or monthly")
	}
	return out, nil
}

func ValidateTaskOccurrenceRequest(req TaskOccurrenceRequest) error {
	if err := CheckText(req.PeriodKey, "period_key", 128, true); err != nil {
		return err
	}
	if req.SpecGeneration <= 0 || req.ScheduleRevision <= 0 || req.ProjectEpoch < 0 || req.BusyDeferredSec < 0 {
		return Fail(Invalid, "occurrence request requires positive spec_generation and schedule_revision, non-negative project_epoch and non-negative busy_deferred_seconds")
	}
	return nil
}

type localTuple [6]int

func tupleOf(t time.Time, loc *time.Location) localTuple {
	in := t.In(loc)
	y, m, d := in.Date()
	h, min, s := in.Clock()
	return localTuple{y, int(m), d, h, min, s}
}

func compareTuple(a, b localTuple) int {
	for i := range a {
		if a[i] < b[i] {
			return -1
		}
		if a[i] > b[i] {
			return 1
		}
	}
	return 0
}

// ResolveLocalWallTime maps a calendar date and wall-clock hour:minute in loc
// to an authoritative UTC timestamp:
//   - When the local time occurs twice (DST fall-back), the earliest UTC
//     occurrence is selected so the period triggers once at first arrival.
//   - When the local time is skipped (DST spring-forward gap), the exact first
//     valid instant at the forward transition is selected, never an earlier hour.
func ResolveLocalWallTime(loc *time.Location, year int, month time.Month, day, hour, minute int) time.Time {
	target := localTuple{year, int(month), day, hour, minute, 0}
	approx := time.Date(year, month, day, hour, minute, 0, 0, loc).UTC()

	// Check for exact existence across [-3h, +3h] around approx in 15-minute steps
	// (handles 30m, 45m, 1h and 2h offset shifts) and pick the earliest exact match.
	for delta := -3 * time.Hour; delta <= 3*time.Hour; delta += 15 * time.Minute {
		cand := approx.Add(delta)
		if tupleOf(cand, loc) == target {
			return cand
		}
	}

	// Nonexistent wall time (forward DST gap): find the earliest UTC second in
	// [approx-4h, approx+4h] whose local calendar tuple is >= target.
	lowSec := approx.Add(-4 * time.Hour).Unix()
	highSec := approx.Add(4 * time.Hour).Unix()
	// Advance lowSec past any fall-back pre-fold mismatch if needed, then binary search.
	best := highSec
	// Scan in 15-minute coarse steps first so we locate the exact monotonic bracket
	// crossing (< target) -> (>= target).
	prev := lowSec
	for sec := lowSec; sec <= highSec; sec += 900 {
		if compareTuple(tupleOf(time.Unix(sec, 0), loc), target) >= 0 {
			best = sec
			break
		}
		prev = sec
	}
	lo, hi := prev, best
	for lo < hi {
		mid := lo + (hi-lo)/2
		if compareTuple(tupleOf(time.Unix(mid, 0), loc), target) >= 0 {
			hi = mid
		} else {
			lo = mid + 1
		}
	}
	return time.Unix(lo, 0).UTC()
}

func civilDays(year int, month time.Month, day int) int64 {
	return time.Date(year, month, day, 0, 0, 0, 0, time.UTC).Unix() / 86400
}

func dateFromCivilDays(days int64) (int, time.Month, int) {
	return time.Unix(days*86400, 0).UTC().Date()
}

func isoWeekday(year int, month time.Month, day int) int {
	wd := time.Date(year, month, day, 0, 0, 0, 0, time.UTC).Weekday()
	if wd == time.Sunday {
		return 7
	}
	return int(wd)
}

func daysInMonth(year int, month time.Month) int {
	return time.Date(year, month+1, 0, 0, 0, 0, 0, time.UTC).Day()
}

func addMonths(year int, month time.Month, delta int) (int, time.Month) {
	total := year*12 + (int(month) - 1) + delta
	y := total / 12
	m := total % 12
	if m < 0 {
		y--
		m += 12
	}
	return y, time.Month(m + 1)
}

// EvaluateRecurrence computes the bounded eligible due periods up to nowUnix and
// the next future period (> nowUnix) in O(MaxCatchUp) deterministic calendar steps,
// without iterating historical periods since FirstEligibleAt.
func EvaluateRecurrence(rule RecurrenceRule, nowUnix int64, generated map[string]bool) (due []PeriodWindow, next *PeriodWindow, err error) {
	r, err := rule.Normalize()
	if err != nil {
		return nil, nil, err
	}
	loc, err := LoadRecurrenceLocation(r.Timezone)
	if err != nil {
		return nil, nil, err
	}
	floorAt := max(r.FirstEligibleAt, r.EffectiveFromAt)
	maxLookback := 1
	if r.MissedPolicy == MissedPolicyCatchUp {
		maxLookback = r.MaxCatchUp
	}

	candidates, err := generateWindowNear(r, loc, nowUnix, floorAt, maxLookback)
	if err != nil {
		return nil, nil, err
	}

	var dueAll []PeriodWindow
	for _, p := range candidates {
		if p.DueAt < floorAt {
			continue
		}
		if r.UntilAt != 0 && p.DueAt > r.UntilAt {
			continue
		}
		if p.DueAt <= nowUnix {
			dueAll = append(dueAll, p)
		} else if next == nil || p.DueAt < next.DueAt {
			copyP := p
			next = &copyP
		}
	}

	if r.MissedPolicy == MissedPolicySkip {
		if len(dueAll) > 0 {
			latest := dueAll[len(dueAll)-1]
			if !generated[latest.PeriodKey] {
				due = []PeriodWindow{latest}
			}
		}
		return due, next, nil
	}

	if len(dueAll) > r.MaxCatchUp {
		dueAll = dueAll[len(dueAll)-r.MaxCatchUp:]
	}
	for _, p := range dueAll {
		if !generated[p.PeriodKey] {
			due = append(due, p)
		}
	}
	return due, next, nil
}

func generateWindowNear(r RecurrenceRule, loc *time.Location, nowUnix, floorAt int64, lookback int) ([]PeriodWindow, error) {
	switch r.Cadence {
	case CadenceHourly:
		step := int64(r.Interval) * 3600
		firstBase := time.Unix(r.FirstEligibleAt, 0).UTC()
		firstSlot := time.Date(firstBase.Year(), firstBase.Month(), firstBase.Day(), firstBase.Hour(), r.Minute, 0, 0, time.UTC).Unix()
		if firstSlot < r.FirstEligibleAt {
			firstSlot += 3600
		}
		target := max(nowUnix, floorAt)
		var centerIdx int64
		if target > firstSlot {
			centerIdx = (target - firstSlot) / step
		}
		startIdx := max(int64(0), centerIdx-int64(lookback)-2)
		endIdx := centerIdx + 3
		out := make([]PeriodWindow, 0, int(endIdx-startIdx+1))
		for idx := startIdx; idx <= endIdx; idx++ {
			dueAt := firstSlot + idx*step
			dueTime := time.Unix(dueAt, 0).UTC()
			localLabel := dueTime.In(loc).Format("2006-01-02 15:04 MST")
			out = append(out, PeriodWindow{
				PeriodKey:   "hourly:" + dueTime.Format("2006-01-02T15:04Z"),
				Label:       localLabel,
				WindowStart: dueAt,
				WindowEnd:   dueAt + step,
				DueAt:       dueAt,
			})
		}
		return out, nil

	case CadenceDaily:
		firstLocal := time.Unix(r.FirstEligibleAt, 0).In(loc)
		fy, fm, fd := firstLocal.Date()
		if ResolveLocalWallTime(loc, fy, fm, fd, r.Hour, r.Minute).Unix() < r.FirstEligibleAt {
			fy, fm, fd = dateFromCivilDays(civilDays(fy, fm, fd) + 1)
		}
		anchorDays := civilDays(fy, fm, fd)
		targetLocal := time.Unix(max(nowUnix, floorAt), 0).In(loc)
		ty, tm, td := targetLocal.Date()
		diffDays := civilDays(ty, tm, td) - anchorDays
		var centerIdx int64
		if diffDays > 0 {
			centerIdx = diffDays / int64(r.Interval)
		}
		startIdx := max(int64(0), centerIdx-int64(lookback)-2)
		endIdx := centerIdx + 3
		out := make([]PeriodWindow, 0, int(endIdx-startIdx+1))
		for idx := startIdx; idx <= endIdx; idx++ {
			y, m, d := dateFromCivilDays(anchorDays + idx*int64(r.Interval))
			ny, nm, nd := dateFromCivilDays(anchorDays + (idx+1)*int64(r.Interval))
			dueAt := ResolveLocalWallTime(loc, y, m, d, r.Hour, r.Minute).Unix()
			endAt := ResolveLocalWallTime(loc, ny, nm, nd, r.Hour, r.Minute).Unix()
			label := fmt.Sprintf("%04d-%02d-%02d", y, int(m), d)
			out = append(out, PeriodWindow{
				PeriodKey:   "daily:" + label,
				Label:       label,
				WindowStart: dueAt,
				WindowEnd:   endAt,
				DueAt:       dueAt,
			})
		}
		return out, nil

	case CadenceWeekly:
		firstLocal := time.Unix(r.FirstEligibleAt, 0).In(loc)
		fy, fm, fd := firstLocal.Date()
		firstMonday := civilDays(fy, fm, fd) - int64(isoWeekday(fy, fm, fd)-1)
		// Advance to the next calendar week only if NO selected weekday in the
		// initial week occurs at or after FirstEligibleAt.
		hasEligibleInFirstWeek := false
		for _, wd := range r.Weekdays {
			wy, wm, wdDay := dateFromCivilDays(firstMonday + int64(wd-1))
			if ResolveLocalWallTime(loc, wy, wm, wdDay, r.Hour, r.Minute).Unix() >= r.FirstEligibleAt {
				hasEligibleInFirstWeek = true
				break
			}
		}
		if !hasEligibleInFirstWeek {
			firstMonday += 7
		}
		targetLocal := time.Unix(max(nowUnix, floorAt), 0).In(loc)
		ty, tm, td := targetLocal.Date()
		targetMonday := civilDays(ty, tm, td) - int64(isoWeekday(ty, tm, td)-1)
		diffWeeks := (targetMonday - firstMonday) / 7
		var centerWeekIdx int64
		if diffWeeks > 0 {
			centerWeekIdx = diffWeeks / int64(r.Interval)
		}
		weeksBack := (lookback / max(1, len(r.Weekdays))) + 2
		startWeekIdx := max(int64(0), centerWeekIdx-int64(weeksBack))
		endWeekIdx := centerWeekIdx + 2
		type rawSlot struct {
			key   string
			label string
			dueAt int64
		}
		var slots []rawSlot
		for wIdx := startWeekIdx; wIdx <= endWeekIdx+1; wIdx++ {
			monday := firstMonday + wIdx*int64(r.Interval)*7
			for _, wd := range r.Weekdays {
				y, m, d := dateFromCivilDays(monday + int64(wd-1))
				dueAt := ResolveLocalWallTime(loc, y, m, d, r.Hour, r.Minute).Unix()
				label := fmt.Sprintf("%04d-%02d-%02d", y, int(m), d)
				slots = append(slots, rawSlot{key: "weekly:" + label, label: label, dueAt: dueAt})
			}
		}
		out := make([]PeriodWindow, 0, len(slots)-1)
		for i := 0; i+1 < len(slots); i++ {
			out = append(out, PeriodWindow{
				PeriodKey:   slots[i].key,
				Label:       slots[i].label,
				WindowStart: slots[i].dueAt,
				WindowEnd:   slots[i+1].dueAt,
				DueAt:       slots[i].dueAt,
			})
		}
		return out, nil

	case CadenceMonthly:
		firstLocal := time.Unix(r.FirstEligibleAt, 0).In(loc)
		fy, fm, _ := firstLocal.Date()
		fd := min(r.MonthDay, daysInMonth(fy, fm))
		if ResolveLocalWallTime(loc, fy, fm, fd, r.Hour, r.Minute).Unix() < r.FirstEligibleAt {
			fy, fm = addMonths(fy, fm, 1)
		}
		targetLocal := time.Unix(max(nowUnix, floorAt), 0).In(loc)
		ty, tm, _ := targetLocal.Date()
		diffMonths := (ty-fy)*12 + int(tm-fm)
		var centerIdx int
		if diffMonths > 0 {
			centerIdx = diffMonths / r.Interval
		}
		startIdx := max(0, centerIdx-lookback-2)
		endIdx := centerIdx + 3
		out := make([]PeriodWindow, 0, endIdx-startIdx+1)
		for idx := startIdx; idx <= endIdx; idx++ {
			y, m := addMonths(fy, fm, idx*r.Interval)
			d := min(r.MonthDay, daysInMonth(y, m))
			ny, nm := addMonths(fy, fm, (idx+1)*r.Interval)
			nd := min(r.MonthDay, daysInMonth(ny, nm))
			dueAt := ResolveLocalWallTime(loc, y, m, d, r.Hour, r.Minute).Unix()
			endAt := ResolveLocalWallTime(loc, ny, nm, nd, r.Hour, r.Minute).Unix()
			label := fmt.Sprintf("%04d-%02d", y, int(m))
			out = append(out, PeriodWindow{
				PeriodKey:   "monthly:" + label,
				Label:       label,
				WindowStart: dueAt,
				WindowEnd:   endAt,
				DueAt:       dueAt,
			})
		}
		return out, nil
	}
	return nil, Fail(Invalid, "unsupported recurrence cadence")
}
