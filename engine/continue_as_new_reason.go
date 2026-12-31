package engine

// continueAsNewSuspendReason is the SuspendError.Reason of a continue-as-new suspension, set by ContinueAsNew, ContinueAsNewWithVersion and their replay halves,
// and read by suspendedForContinueAsNew, on which guestDrainIsExempt depends: a drain is exempt from the post-suspension refusal only for this reason. One name for
// all of them makes a typo at any site a compile error instead of a silent change to which drains are exempt (cleat#4304). Named like shutdownSuspendReason.
//
// It lives in its own file, not in lifecycle.go, because the host-call conformance tables cite lifecycle.go by line number: a constant added there would move
// every cited line.
const continueAsNewSuspendReason = "continue_as_new"
