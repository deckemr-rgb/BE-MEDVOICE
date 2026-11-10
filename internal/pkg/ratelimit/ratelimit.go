// Package ratelimit membatasi jumlah percobaan per kunci dalam jendela waktu tetap, di memori proses.
//
// Batas berlaku per instance server, bukan global. Untuk satu-dua instance di belakang reverse proxy itu memadai;
// kegagalan terburuk membuka paling banyak (jumlah instance x batas), bukan tanpa batas.
package ratelimit

import (
	"sync"
	"time"
)

type bucket struct {
	count   int
	resetAt time.Time
}

// Limiter menghitung percobaan per kunci; batas maksimum ditentukan pemanggil per kunci (mis. per RS). Aman dipakai bersamaan.
type Limiter struct {
	window time.Duration
	now    func() time.Time

	mu      sync.Mutex
	buckets map[string]*bucket
}

// New membuat pembatas dengan jendela tetap (mis. 1 menit).
func New(window time.Duration) *Limiter {
	return &Limiter{window: window, now: time.Now, buckets: make(map[string]*bucket)}
}

func (l *Limiter) current(key string, now time.Time) *bucket {
	b := l.buckets[key]
	if b == nil || !now.Before(b.resetAt) {
		return nil
	}
	return b
}

// Allow menghitung satu percobaan dan melaporkan apakah masih dalam batas max untuk jendela ini.
func (l *Limiter) Allow(key string, max int) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	b := l.current(key, now)
	if b == nil {
		l.sweep(now)
		b = &bucket{resetAt: now.Add(l.window)}
		l.buckets[key] = b
	}
	if b.count >= max {
		return false
	}
	b.count++
	return true
}

// RetryAfter: sisa waktu sampai jendela kunci berakhir (0 bila tidak ada jendela aktif).
func (l *Limiter) RetryAfter(key string) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if b := l.current(key, now); b != nil {
		return b.resetAt.Sub(now)
	}
	return 0
}

// sweep membuang keranjang kedaluwarsa agar memori tidak tumbuh tanpa batas; hanya bila peta sudah besar.
func (l *Limiter) sweep(now time.Time) {
	if len(l.buckets) < 1024 {
		return
	}
	for k, b := range l.buckets {
		if !now.Before(b.resetAt) {
			delete(l.buckets, k)
		}
	}
}
