package a

import "time"

const layout = "12345"

func f(s string) {
	time.Parse("12345", s) // want `parsing time`
	time.Parse(layout, s)  // want `parsing time`
	time.Parse(time.RFC3339Nano, s)
	time.Parse(time.Kitchen, s)
	time.Parse(time.StampNano, s)
	time.Parse("2006-01-02 15:04:05 -07:00", s)
	time.Parse("20060102T150405Z0700", s)
	time.Parse("_2 Jan 06", s)
	time.Parse("__2 2006", s)
	time.Parse("YYYY-MM-DD", s)
	time.Parse(s, s)
}
