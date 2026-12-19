package support

// Session is reached from a test of another package.
type Session struct{}

func Dial() *Session { return nil }

type Closer interface{ Shut() error } // want `exported method Closer.Shut is not used in the module`

// Conn is converted to Closer in a test of another package only.
type Conn struct{}

func (Conn) Shut() error { return nil }

func (Conn) Spare() {} // want `exported method Conn.Spare is not used in the module`
