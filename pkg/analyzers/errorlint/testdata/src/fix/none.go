package fix

// none has a doc comment.
func none(err error) bool {
	return err == errX // want `errors.Is`
}
