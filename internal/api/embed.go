package api

import (
	"net/http"

	"github.com/andrdru/reqpad/web"
)

func staticHandler() http.Handler {
	return http.FileServerFS(web.FS)
}
