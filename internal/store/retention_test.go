package store

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestRetainByAgeAndSize(t *testing.T) {
	r, err := OpenReader(FolderURL(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	now := time.Date(2026, 10, 6, 12, 30, 0, 0, time.UTC)
	put := func(key string, n int) {
		t.Helper()
		if err := r.Put(ctx, key, []byte(strings.Repeat("x", n))); err != nil {
			t.Fatal(err)
		}
	}
	old := now.Add(-8 * 24 * time.Hour).Truncate(time.Hour)
	a, b := now.Add(-3*time.Hour).Truncate(time.Hour), now.Add(-2*time.Hour).Truncate(time.Hour)
	put(BatchKey(Traces, old, "laptop", NewULID(old), "local.x", 0, 1), 10)
	put(PartKey(Traces, old, 1), 10)
	put(IndexKey(old.Truncate(24*time.Hour)), 10)
	put(RollupKey(RollupRuns, Daily, old), 10)                           // rollups outlive records
	put(RollupKey(RollupRuns, Monthly, now.AddDate(-14, 0, 0)), 10)      // but not 13 months
	put(BatchKey(Traces, a, "laptop", NewULID(a), "local.x", 0, 1), 100) // the oldest hour kept by age
	put(PartKey(Logs, a, 1), 100)
	put(ManifestKey(Logs, a, 1), 1)
	put(BatchKey(Metrics, b, "laptop", NewULID(b), "local.x", 0, 1), 100)
	put("registries/laptop/ynh/1.0.0/abc.json", 10) // never retention's

	got, err := Retain(ctx, r, Retention{Records: 7 * 24 * time.Hour, Rollups: 396 * 24 * time.Hour, MaxBytes: 150}, now)
	if err != nil {
		t.Fatal(err)
	}
	if got.ByAge != 4 || got.BySize != 3 {
		t.Fatalf("retained = %+v, want 4 by age (old batch, part, index; 14-month rollup) and hour a's 3 by size", got)
	}
	var left []string
	for _, p := range []string{"traces/", "logs/", "metrics/", "compacted/", "index/", "rollups/", "registries/"} {
		ks, _ := r.List(ctx, p)
		left = append(left, ks...)
	}
	want := []string{"metrics/", "rollups/runs/daily/", "registries/"}
	if len(left) != 3 {
		t.Fatalf("left %v", left)
	}
	for i, w := range want {
		if !strings.HasPrefix(left[i], w) {
			t.Fatalf("left %v", left)
		}
	}
}

func TestSpanOnlyKnowsReadersKeys(t *testing.T) {
	at := time.Date(2026, 10, 6, 0, 0, 0, 0, time.UTC)
	for key, want := range map[string]time.Duration{
		RollupKey(RollupMetrics, Monthly, at): 31 * 24 * time.Hour,
		RollupKey(RollupMetrics, Daily, at):   24 * time.Hour,
		IndexKey(at):                          24 * time.Hour,
		ManifestKey(Traces, at, 2):            time.Hour,
	} {
		from, to, _, ok := Span(key)
		if !ok || to.Sub(from) != want {
			t.Errorf("%s = %v..%v %v", key, from, to, ok)
		}
	}
	for _, key := range []string{"registries/x/y/z.json", "index/items/2026/13/01.parquet", "rollups/other/daily/2026-10-06.parquet"} {
		if _, _, _, ok := Span(key); ok {
			t.Errorf("%s has a span", key)
		}
	}
}

// A bucket's lifecycle rules are its retention, so Retain sends an S3 store nothing: no listing
// and no delete (ynr #269).
func TestRetainLeavesAnS3StoreAlone(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusForbidden)
	}))
	defer srv.Close()
	t.Setenv("AWS_ACCESS_KEY_ID", "test")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "test")
	r, err := OpenReader("s3://bucket/ynr?region=eu-west-2&path_style=true&cache=" + url.QueryEscape(t.TempDir()) +
		"&endpoint=" + url.QueryEscape(srv.URL))
	if err != nil {
		t.Fatal(err)
	}
	got, err := Retain(t.Context(), r, Retention{Records: time.Hour, Rollups: time.Hour, MaxBytes: 1}, time.Now())
	if err != nil || got != (Retained{}) || requests.Load() != 0 {
		t.Fatalf("retained %+v, %v, after %d requests; want nothing asked of the bucket", got, err, requests.Load())
	}
}

// With HoldUnrolled, a day's spans and metrics stay until the day has its rollups, by age and by
// size, and logs, which have no rollup, do not wait.
func TestRetainHoldsUnrolledDays(t *testing.T) {
	r, err := OpenReader(FolderURL(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	now := time.Date(2026, 10, 20, 12, 30, 0, 0, time.UTC)
	put := func(key string) string {
		t.Helper()
		if err := r.Put(ctx, key, []byte(strings.Repeat("x", 10))); err != nil {
			t.Fatal(err)
		}
		return key
	}
	old := now.Add(-10 * 24 * time.Hour).Truncate(time.Hour)
	newer, open := old.Add(24*time.Hour), now.Add(-2*time.Hour).Truncate(time.Hour)
	batch := put(BatchKey(Traces, old, "laptop", NewULID(old), "local.x", 0, 1))
	part := put(PartKey(Metrics, old, 1))
	put(BatchKey(Logs, old, "laptop", NewULID(old), "local.x", 0, 1))
	after := put(BatchKey(Logs, newer, "laptop", NewULID(newer), "local.x", 0, 1))
	today := put(BatchKey(Traces, open, "laptop", NewULID(open), "local.x", 0, 1))
	has := func(want ...string) {
		t.Helper()
		var got []string
		for _, prefix := range []string{Traces + "/", Logs + "/", Metrics + "/", "compacted/"} {
			keys, err := r.List(ctx, prefix)
			if err != nil {
				t.Fatal(err)
			}
			got = append(got, keys...)
		}
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Fatalf("have %v\nwant %v", got, want)
		}
	}
	retain := func(p Retention) {
		t.Helper()
		p.HoldUnrolled = true
		if _, err := Retain(ctx, r, p, now); err != nil {
			t.Fatal(err)
		}
	}

	// By age, only the logs go.
	retain(Retention{Records: 7 * 24 * time.Hour})
	has(batch, part, today)
	// By size, nothing newer than the unrolled day goes in its place.
	after = put(after)
	retain(Retention{MaxBytes: 1})
	has(batch, part, after, today)

	// Once the day is rolled up it goes. It is the oldest with records, so runs alone would do.
	put(RollupKey(RollupRuns, Daily, old))
	retain(Retention{Records: 7 * 24 * time.Hour})
	has(today)
	// The open day cannot be rolled up, so the size cap applies to it.
	retain(Retention{MaxBytes: 1})
	has()
}
