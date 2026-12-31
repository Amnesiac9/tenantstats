// Prints which tenants had the app installed in a month, for how many days, and what they used.
//
//	go run github.com/Amnesiac9/tenantstats/cmd/tenantreport -month 2026-12
//
// Reads the Postgres database in DB_STRING.
package main

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/Amnesiac9/tenantstats"
	_ "github.com/jackc/pgx/v5/stdlib"
)

func main() {
	month := flag.String("month", "", "month to report on, like 2026-12 (default last month)")
	flag.Parse()

	if err := run(*month); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(month string) error {
	if month == "" {
		month = tenantstats.LastMonth()
	}

	// Without this, pgx would quietly try localhost.
	dsn := os.Getenv("DB_STRING")
	if dsn == "" {
		return errors.New("DB_STRING is not set")
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return err
	}
	defer db.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	report, err := tenantstats.MonthReport(ctx, db, month)
	if err != nil {
		return err
	}
	return report.Write(os.Stdout)
}
