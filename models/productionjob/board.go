package productionjob

import (
	"sort"
	"time"
)

// Row is one open job as the merchant's board shows it.
type Row struct {
	Id              string     `json:"id"`
	OrderId         string     `json:"orderId"`
	LineIndex       int        `json:"lineIndex"`
	VariantId       string     `json:"variantId,omitempty"`
	SKU             string     `json:"sku,omitempty"`
	Title           string     `json:"title,omitempty"`
	Quantity        int        `json:"quantity"`
	SupplierId      string     `json:"supplierId,omitempty"`
	Status          string     `json:"status"`
	ExpectedReadyAt *time.Time `json:"expectedReadyAt,omitempty"`
	Overdue         bool       `json:"overdue"`
}

// Column is the open jobs in one state.
type Column struct {
	Status  string `json:"status"`
	Jobs    int    `json:"jobs"`
	Units   int    `json:"units"`
	Overdue int    `json:"overdue"`
	Rows    []Row  `json:"rows"`
}

// Board is every open made-to-order line, grouped by state in the order the
// work moves through them. Every open state has a column, empty or not, so a
// page lays out the same board each day.
type Board struct {
	Columns []Column `json:"columns"`
	Jobs    int      `json:"jobs"`
	Units   int      `json:"units"`
	Overdue int      `json:"overdue"`
}

// BuildBoard groups the open jobs among jobs by state. A closed job (shipped,
// cancelled) is not on the board. Within a column the job due soonest is first,
// a job with no expected date last, ties by id, so the order is stable.
func BuildBoard(jobs []*Job, now time.Time) Board {
	b := Board{Columns: make([]Column, len(OpenStates))}
	at := make(map[string]int, len(OpenStates))
	for i, s := range OpenStates {
		b.Columns[i] = Column{Status: s, Rows: []Row{}}
		at[s] = i
	}
	for _, j := range jobs {
		i, open := at[j.Status]
		if !open {
			continue
		}
		over := j.Overdue(now)
		col := &b.Columns[i]
		col.Rows = append(col.Rows, Row{
			Id: j.Id(), OrderId: j.OrderId, LineIndex: j.LineIndex,
			VariantId: j.VariantId, SKU: j.SKU, Title: j.Title, Quantity: j.Quantity,
			SupplierId: j.SupplierId, Status: j.Status,
			ExpectedReadyAt: j.ExpectedReadyAt, Overdue: over,
		})
		col.Jobs++
		col.Units += j.Quantity
		b.Jobs++
		b.Units += j.Quantity
		if over {
			col.Overdue++
			b.Overdue++
		}
	}
	for i := range b.Columns {
		rows := b.Columns[i].Rows
		sort.SliceStable(rows, func(a, c int) bool {
			ea, ec := rows[a].ExpectedReadyAt, rows[c].ExpectedReadyAt
			switch {
			case ea != nil && ec != nil && !ea.Equal(*ec):
				return ea.Before(*ec)
			case (ea == nil) != (ec == nil):
				return ea != nil
			}
			return rows[a].Id < rows[c].Id
		})
	}
	return b
}
