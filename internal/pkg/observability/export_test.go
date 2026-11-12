package observability

import "github.com/getsentry/sentry-go"

// InitForTest memasang klien dengan transport palsu dan BeforeSend produksi.
func InitForTest(cfg Config, tr sentry.Transport) error { return initWith(cfg, tr) }
