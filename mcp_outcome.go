package main

// Outcome codes (u06): what happened to a request, from the agent's point of
// view. state stays as before for compatibility; outcome separates "the
// command ran and exited with some code" from "the gate never ran it".
const (
	outcomePending    = "pending"     // awaiting human approval
	outcomeRunning    = "running"     // running (approved or approval-bypassed)
	outcomeCompleted  = "completed"   // ran to the end; exit_code holds the code (non-zero included)
	outcomeGateFailed = "gate_failed" // the gate did not run it: rejected, expired, withdrawn, connect, auth, host key...
	outcomeAborted    = "aborted"     // started but did not finish: timeout, canceled, interrupted
)

var requestOutcomes = []string{outcomePending, outcomeRunning, outcomeCompleted, outcomeGateFailed, outcomeAborted}

// exitedNonzero reports whether a finished request ran to the end with a
// non-zero exit code: the command's result, not a gate failure.
func exitedNonzero(req CommandRequest) bool {
	return req.ErrorKind == "exit_nonzero"
}

// requestOutcome classifies a request (u06). gateReason is set only for
// gate_failed and aborted: the state (rejected / expired / withdrawn /
// interrupted) or the error_kind (connect / auth / timeout ...).
func requestOutcome(req CommandRequest) (outcome string, gateReason string) {
	switch req.Status {
	case statePending:
		return outcomePending, ""
	case stateRunning, stateAutoRunning:
		return outcomeRunning, ""
	case stateSucceeded, stateAutoSucceeded:
		return outcomeCompleted, ""
	case stateRejected, stateExpired, stateWithdrawn:
		return outcomeGateFailed, req.Status
	case stateInterrupted:
		return outcomeAborted, stateInterrupted
	case stateFailed, stateAutoFailed:
		switch req.ErrorKind {
		case "exit_nonzero":
			return outcomeCompleted, ""
		case "timeout", "canceled", aiErrorKindIncomplete:
			return outcomeAborted, req.ErrorKind
		case "":
			if req.ExitCode != nil {
				return outcomeCompleted, ""
			}
			return outcomeGateFailed, req.Status
		}
		return outcomeGateFailed, req.ErrorKind
	}
	return "", ""
}
