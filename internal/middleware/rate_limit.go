package middleware

import (
	"net/http"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
)

type rateBucket struct {
	count   int
	resetAt time.Time
}

type IPRateLimiter struct {
	mu      sync.Mutex
	window  time.Duration
	maxReqs int
	buckets map[string]rateBucket
}

func NewIPRateLimiter(window time.Duration, maxReqs int) *IPRateLimiter {
	return &IPRateLimiter{
		window:  window,
		maxReqs: maxReqs,
		buckets: make(map[string]rateBucket),
	}
}

func (l *IPRateLimiter) Reset() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.buckets = make(map[string]rateBucket)
}

func (l *IPRateLimiter) Middleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		ip := c.ClientIP()
		if ip == "" {
			ip = "unknown"
		}

		now := time.Now()
		l.mu.Lock()
		b, exists := l.buckets[ip]
		if !exists || now.After(b.resetAt) {
			b = rateBucket{
				count:   0,
				resetAt: now.Add(l.window),
			}
		}
		b.count++
		l.buckets[ip] = b
		overLimit := b.count > l.maxReqs
		l.mu.Unlock()

		if overLimit {
			c.AbortWithStatusJSON(http.StatusTooManyRequests, gin.H{
				"error":   "TOO_MANY_REQUESTS",
				"message": "Çok fazla istek gönderildi. Lütfen daha sonra tekrar deneyin.",
			})
			return
		}

		c.Next()
	}
}
