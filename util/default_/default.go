package default_

import (
	nethttp "net/http"

	"zap-proto.io/zip"

	"hanzo.ai/commerce/config"
	"hanzo.ai/commerce/log"
	"hanzo.ai/commerce/middleware"

	// "hanzo.ai/commerce/util/exec"
	hashid "hanzo.ai/commerce/util/hashid/http"
	"hanzo.ai/commerce/util/router"
	"hanzo.ai/commerce/util/task"
	"hanzo.ai/commerce/util/template"

	// Imported for side-effect, ensures tasks are registered
	_ "hanzo.ai/commerce/api/checkout/tasks"
	// Deprecated: retained solely to drain queued "email-send" tasks via commerce/mail.
	_ "hanzo.ai/commerce/email/tasks"
	_ "hanzo.ai/commerce/models/fixtures"
	_ "hanzo.ai/commerce/models/referrer/tasks"
	_ "hanzo.ai/commerce/models/webhook/tasks"
	_ "hanzo.ai/commerce/util/aggregate/tasks"
	// _ "hanzo.ai/commerce/thirdparty/salesforce/tasks"
)

func Init(app *zip.App) {
	router := router.New(app, "default")

	// Index, development has nice index with links
	if config.IsDevelopment {
		router.Raw(nethttp.MethodGet, "/", func(c *zip.Ctx) error {
			return template.Render(c, "index.html")
		})
	} else {
		router.Raw(nethttp.MethodGet, "/", func(c *zip.Ctx) error {
			return c.String(200, "ok")
		})
	}

	// Monitoring test
	router.Raw(nethttp.MethodGet, "/wake-up", func(c *zip.Ctx) error {
		log.Panic("I think I heard, I think I heard a shot.")
		return nil
	})

	// Setup routes for tasks
	task.SetupRoutes(router)

	// Setup hashid routes
	hashid.SetupRoutes(router)

	// Development-only routes below
	if config.IsProduction {
		return
	}

	// Static assets
	router.Raw(nethttp.MethodGet, "/static/*file", middleware.Static("static/"))
	router.Raw(nethttp.MethodGet, "/assets/*file", middleware.Static("assets/"))
}
