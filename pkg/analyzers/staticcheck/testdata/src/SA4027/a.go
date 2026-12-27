package a

import "net/url"

func f(u *url.URL) {
	u.Query().Set("a", "b") // want `returns a copy of the query`
	u.Query().Add("a", "b") // want `returns a copy of the query`
	u.Query().Del("a")      // want `returns a copy of the query`
	_ = u.Query().Get("a")
	q := u.Query()
	q.Set("a", "b")
	u.RawQuery = q.Encode()
}
