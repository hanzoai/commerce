package billing

import (
	"zap-proto.io/zip"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/middleware"
	"hanzo.ai/commerce/models/refund"
	"hanzo.ai/commerce/util/json/http"
)

// GetRefund retrieves a refund by ID.
//
//	GET /v1/billing/refunds/:id
func GetRefund(c *zip.Ctx) error {
	org := middleware.GetOrganization(c)
	db := datastore.New(org.Namespaced(c.Context()))

	r := refund.New(db)
	if err := r.GetById(c.Param("id")); err != nil {
		return http.Fail(c, 404, "refund not found", err)
	}

	return c.JSON(200, refundResponse(r))
}

// ListRefunds lists refunds, optionally filtered by paymentIntentId or invoiceId.
//
//	GET /v1/billing/refunds?paymentIntentId=...&invoiceId=...
func ListRefunds(c *zip.Ctx) error {
	org := middleware.GetOrganization(c)
	db := datastore.New(org.Namespaced(c.Context()))

	rootKey := db.NewKey("synckey", "", 1, nil)
	refunds := make([]*refund.Refund, 0)
	q := refund.Query(db).Ancestor(rootKey)

	if piId := c.Query("paymentIntentId"); piId != "" {
		q = q.Filter("PaymentIntentId=", piId)
	}
	if invId := c.Query("invoiceId"); invId != "" {
		q = q.Filter("InvoiceId=", invId)
	}

	iter := q.Order("-Created").Run()
	defer closeIter(iter)
	for {
		r := refund.New(db)
		if _, err := iter.Next(r); err != nil {
			break
		}
		refunds = append(refunds, r)
	}

	results := make([]map[string]interface{}, len(refunds))
	for i, r := range refunds {
		results[i] = refundResponse(r)
	}
	return c.JSON(200, results)
}

func refundResponse(r *refund.Refund) map[string]interface{} {
	resp := map[string]interface{}{
		"id":       r.Id(),
		"amount":   r.Amount,
		"currency": r.Currency,
		"status":   r.Status,
		"created":  r.CreatedAt,
	}
	if r.PaymentIntentId != "" {
		resp["paymentIntentId"] = r.PaymentIntentId
	}
	if r.InvoiceId != "" {
		resp["invoiceId"] = r.InvoiceId
	}
	if r.Reason != "" {
		resp["reason"] = r.Reason
	}
	if r.ProviderRef != "" {
		resp["providerRef"] = r.ProviderRef
	}
	if r.ReceiptNumber != "" {
		resp["receiptNumber"] = r.ReceiptNumber
	}
	if r.FailureReason != "" {
		resp["failureReason"] = r.FailureReason
	}
	if r.Metadata != nil {
		resp["metadata"] = r.Metadata
	}
	return resp
}
