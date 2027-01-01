package rest

import (
	"context"
	"sync"
	"time"
)

const testAdminToken = "test-admin-token-0123456789abcdef"

// fakeAuditor records failed logins.
type fakeAuditor struct {
	mu  sync.Mutex
	ips []string
	err error
}

func (f *fakeAuditor) RecordAuthFailure(_ context.Context, clientIP string, _ time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ips = append(f.ips, clientIP)
	return f.err
}
