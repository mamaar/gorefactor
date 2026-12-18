package support

// Session is reached from a test of another package.
type Session struct{}

func Dial() *Session { return nil }
