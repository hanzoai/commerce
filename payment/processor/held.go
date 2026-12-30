package processor

// AwaitingCapture is an intent the buyer has authorized and nobody has captured:
// no money has moved. It is an answer, not an unknown.
type AwaitingCapture struct{ ID string }

func (e *AwaitingCapture) Error() string  { return "the payment is authorized and not captured" }
func (e *AwaitingCapture) Answered() bool { return true }
