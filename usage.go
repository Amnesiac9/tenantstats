package tenantstats

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"sync"
	"time"
)

const flushEvery = time.Minute

// Usage counts what tenants do, per day. Add only updates a map, and the totals go to the database
// together once a minute, so it's cheap to call from anywhere. A crash loses up to a minute of counts.
//
// The zero value is ready to use. Start saves the counts in the background, and Flush saves what's
// left on shutdown.
type Usage struct {
	mu     sync.Mutex
	counts map[usageKey]int64

	flushing sync.Mutex // Held while saving, so a Flush on shutdown waits for one already going.
}

type usageKey struct {
	day, tenant, metric string
}

// Add adds n to the tenant's count of metric for today.
func (u *Usage) Add(tenant string, metric string, n int) {
	if tenant == "" || n <= 0 {
		return
	}
	u.add(usageKey{day: time.Now().In(zone).Format(time.DateOnly), tenant: tenant, metric: metric}, int64(n))
}

func (u *Usage) add(key usageKey, n int64) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.counts == nil {
		u.counts = make(map[usageKey]int64)
	}
	u.counts[key] += n
}

// Start saves the counts every minute until the process exits. onError gets any error saving them,
// for logging. Counts that fail to save are kept for the next minute.
func (u *Usage) Start(db *sql.DB, onError func(error)) {
	go func() {
		for range time.Tick(flushEvery) {
			if err := u.Flush(db); err != nil {
				onError(err)
			}
		}
	}()
}

// Flush saves the counts now. If it fails, they're kept for the next one.
func (u *Usage) Flush(db *sql.DB) error {
	u.flushing.Lock()
	defer u.flushing.Unlock()

	u.mu.Lock()
	counts := u.counts
	u.counts = nil
	u.mu.Unlock()
	if len(counts) == 0 {
		return nil
	}

	if err := saveUsage(db, counts); err != nil {
		for key, n := range counts {
			u.add(key, n)
		}
		return fmt.Errorf("saving usage: %w", err)
	}
	return nil
}

func saveUsage(db *sql.DB, counts map[usageKey]int64) error {
	type row struct {
		Day    string `json:"day"`
		Tenant string `json:"tenant"`
		Metric string `json:"metric"`
		Count  int64  `json:"count"`
	}
	rows := make([]row, 0, len(counts))
	for key, n := range counts {
		rows = append(rows, row{key.day, key.tenant, key.metric, n})
	}
	data, err := json.Marshal(rows)
	if err != nil {
		return err
	}

	// Sent as JSON so it's one statement for any number of rows. Sorted so two instances saving at
	// once (during a deploy) lock the rows in the same order.
	_, err = exec(db, `
	INSERT INTO tenant_usage (day, tenant, metric, count)
	SELECT day, tenant, metric, count
	FROM jsonb_to_recordset($1::jsonb) AS r (day DATE, tenant TEXT, metric TEXT, count BIGINT)
	ORDER BY day, tenant, metric
	ON CONFLICT (day, tenant, metric) DO UPDATE SET count = tenant_usage.count + EXCLUDED.count`, string(data))
	return err
}
