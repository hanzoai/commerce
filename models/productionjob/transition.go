package productionjob

import (
	"errors"
	"time"
)

// Production states of one made-to-order order line.
const (
	StatusQueued       = "queued"        // sold, not started
	StatusInProduction = "in_production" // the supplier is making it
	StatusQC           = "qc"            // made, being inspected
	StatusQCFailed     = "qc_failed"     // inspection failed; goes back to production
	StatusReady        = "ready"         // passed inspection, waiting to ship
	StatusShipped      = "shipped"       // handed to a carrier (terminal)
	StatusCancelled    = "cancelled"     // abandoned (terminal)
)

// Actions that drive the state machine.
const (
	ActionStart    = "start"     // queued → in_production
	ActionSubmitQC = "submit_qc" // in_production → qc
	ActionPassQC   = "pass_qc"   // qc → ready
	ActionFailQC   = "fail_qc"   // qc → qc_failed
	ActionRework   = "rework"    // qc_failed → in_production
	ActionShip     = "ship"      // ready → shipped
	ActionCancel   = "cancel"    // any open state → cancelled
)

var (
	// ErrUnknownAction is returned for an action the machine does not have.
	ErrUnknownAction = errors.New("productionjob: unknown action")
	// ErrIllegalTransition is returned when the action cannot be taken from the
	// job's current state.
	ErrIllegalTransition = errors.New("productionjob: illegal transition")
)

// move is one row of the transition table: the state an action leads to and the
// states it may be taken from.
type move struct {
	to   string
	from []string
}

var table = map[string]move{
	ActionStart:    {StatusInProduction, []string{StatusQueued}},
	ActionSubmitQC: {StatusQC, []string{StatusInProduction}},
	ActionPassQC:   {StatusReady, []string{StatusQC}},
	ActionFailQC:   {StatusQCFailed, []string{StatusQC}},
	ActionRework:   {StatusInProduction, []string{StatusQCFailed}},
	ActionShip:     {StatusShipped, []string{StatusReady}},
	ActionCancel: {StatusCancelled, []string{
		StatusQueued, StatusInProduction, StatusQC, StatusQCFailed, StatusReady,
	}},
}

// OpenStates are the states a job is still being worked in, in the order the
// work moves through them. Shipped and cancelled jobs are closed.
var OpenStates = []string{
	StatusQueued, StatusInProduction, StatusQC, StatusQCFailed, StatusReady,
}

// Valid reports whether s is a state of the machine.
func Valid(s string) bool {
	return s == StatusShipped || s == StatusCancelled || IsOpen(s)
}

// IsOpen reports whether a job in state s is still being worked.
func IsOpen(s string) bool {
	for _, o := range OpenStates {
		if s == o {
			return true
		}
	}
	return false
}

// Target is the state action leads to.
func Target(action string) (string, bool) {
	m, ok := table[action]
	return m.to, ok
}

// NextStatus computes the state action moves a job in state current to, in the
// manner of approval.NextStatus: a pure function of the table.
//
// replay is true when the job is already in the state the action leads to: the
// action was applied before, so it moves nothing and writes nothing, and the
// caller answers success. That is what makes a retried request, a redelivered
// webhook or a double click harmless without a key. An action from any other
// state it does not list is ErrIllegalTransition and the state is unchanged.
func NextStatus(current, action string) (next string, replay bool, err error) {
	m, ok := table[action]
	if !ok {
		return current, false, ErrUnknownAction
	}
	if current == m.to {
		return current, true, nil
	}
	for _, f := range m.from {
		if current == f {
			return m.to, false, nil
		}
	}
	return current, false, ErrIllegalTransition
}

// ExpectedReady is when a job started at from is due to be ready, leadDays
// later; a negative lead time is none.
func ExpectedReady(from time.Time, leadDays int) time.Time {
	return from.UTC().AddDate(0, 0, max(leadDays, 0))
}
