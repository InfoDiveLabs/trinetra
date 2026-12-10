package web

import (
	"net/http"

	"github.com/InfoDiveLabs/trinetra/internal/safego"
)

func recoverHandler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer safego.Catch("web", func(v any) {
			if v == http.ErrAbortHandler {
				panic(v)
			}
			http.Error(w, "Internal Server Error", http.StatusInternalServerError)
		})
		next.ServeHTTP(w, r)
	})
}
