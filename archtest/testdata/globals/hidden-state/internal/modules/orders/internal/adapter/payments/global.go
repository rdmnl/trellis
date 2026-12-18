package payments

import (
	"log/slog"
	"net/http"
)

func setup() {
	http.DefaultClient.Timeout = 0
	slog.SetDefault(slog.Default())
	http.DefaultServeMux.Handle("/", http.NotFoundHandler())
}
