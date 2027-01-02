package work

import "github.com/thtpark/fdn/internal/domain"

// Only a typed hosted contribution under independent verification needs this
// contract. Neither external observations nor task wording can opt into it.
func hostedSourceGuidance(launch Launch) string {
	if launch.Phase != domain.VerificationRun || launch.Task == nil || launch.Task.ResultSource == nil || launch.Task.ResultSource.Ref == "" {
		return ""
	}
	return "For a hosted contribution with a nonempty result_source.ref, always confirm the repository's default branch contains result_source.commit before proposing \"accept\", even if the task never mentions a merge. If integration is missing, use agent-cli repository merge only after independent review and only when authorized, under your active verification run (FDN_WORK_TASK and FDN_WORK_RUN). Recheck the default branch and include the integration evidence. If blocked or unable to confirm integration, return \"paused\" without a decision and explain why. The controller never merges automatically.\n"
}
