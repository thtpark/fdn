package domain

// RecoveryBudgetExhausted concerns inspection admission, not permission to
// execute. An interruption with no counted failure still has an inspection
// available even when the approved number of retries is zero.
func (t Task) RecoveryBudgetExhausted() bool {
	return t.RecoveryAttempts >= MaxTaskRecoveries || t.Failures > t.RetryPolicy.MaxRetries
}
