package types

type Interval string

const (
	Yearly  Interval = "year"
	Monthly Interval = "month"
	// OneTime is a single non-recurring charge (e.g. a lifetime license):
	// the plan bills once and contributes no MRR.
	OneTime Interval = "one_time"
)

type KYCStatus string

const (
	KYCStatusApproved  KYCStatus = "approved"
	KYCStatusDenied    KYCStatus = "denied"
	KYCStatusPending   KYCStatus = "pending"
	KYCStatusInitiated KYCStatus = "initiated"
)
