package auth

import (
	"net/http"

	"zap-proto.io/zip"
)

func Route(router *zip.Group, args ...zip.Handler) {
	router.Raw(http.MethodPost, "/auth", credentials)
}
