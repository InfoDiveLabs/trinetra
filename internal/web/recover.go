package web

import (
	"net/http"

	"github.com/InfoDiveLabs/trinetra/internal/safego"
)

func recoverHandler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer safego.CatchUnless("web", func(v any) bool { return v == http.ErrAbortHandler }, func(any) {
			http.Error(w, "Internal Server Error", http.StatusInternalServerError)
		})
		next.ServeHTTP(w, r)
	})
}
