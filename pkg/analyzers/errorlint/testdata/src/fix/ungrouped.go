package fix

import "io"
import "os"

func ungrouped(err error) bool {
	return err == io.EOF || err == os.ErrExist // want `errors.Is` `errors.Is`
}
