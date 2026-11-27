package egress

import (
	"net/url"
	"time"
)

func mustURL(s string) *url.URL { u, _ := url.Parse(s); return u }

func fileTime(n int) time.Time { return time.Unix(1_700_000_000+int64(n), 0) }
