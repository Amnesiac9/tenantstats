package tenantstats

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Handler returns the report for a month as JSON, for GET requests like ?month=2026-12. Without a
// month it returns last month.
//
// Requests need the header "Authorization: Bearer <token>". The report lists every tenant, so use a
// long random token. If token is empty every request is refused.
func Handler(db *sql.DB, token string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !authorized(r, token) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}

		month := r.URL.Query().Get("month")
		if month == "" {
			month = LastMonth()
		}
		if _, err := parseMonth(month); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}

		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		report, err := MonthReport(ctx, db, month)
		if err != nil {
			http.Error(w, "building the report: "+err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		json.NewEncoder(w).Encode(report)
	})
}

func authorized(r *http.Request, token string) bool {
	got, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || token == "" {
		return false
	}
	// Hashed so the comparison takes the same time for any length.
	a, b := sha256.Sum256([]byte(got)), sha256.Sum256([]byte(token))
	return subtle.ConstantTimeCompare(a[:], b[:]) == 1
}

// Fetch gets the report for a month like 2026-12 from an app serving Handler at handlerURL.
func Fetch(ctx context.Context, client *http.Client, handlerURL, token, month string) (*Report, error) {
	u, err := url.Parse(handlerURL)
	if err != nil {
		return nil, err
	}
	query := u.Query()
	query.Set("month", month)
	u.RawQuery = query.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)

	res, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(res.Body, 200))
		return nil, fmt.Errorf("got status %d: %s", res.StatusCode, strings.TrimSpace(string(body)))
	}

	var report Report
	if err := json.NewDecoder(res.Body).Decode(&report); err != nil {
		return nil, fmt.Errorf("reading the report: %w", err)
	}
	if report.Month != month {
		return nil, errors.New("got a response that isn't the report for " + month)
	}
	return &report, nil
}
