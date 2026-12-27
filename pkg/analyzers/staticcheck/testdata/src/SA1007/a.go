package a

import "net/url"

func f(s string) {
	url.Parse(":")               // want `is not a valid URL`
	url.Parse("http://a b.com/") // want `is not a valid URL`
	url.Parse("https://golang.org")
	url.Parse(s)
}
