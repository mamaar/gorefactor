package a

import (
	"encoding/json"
	"encoding/xml"
	"io"
)

type chans struct{ C chan int }

type nested struct{ In []map[string]func() }

type skipped struct {
	c    chan int
	D    chan int `json:"-" xml:"-"`
	Name string
}

type custom struct{ C chan int }

func (custom) MarshalJSON() ([]byte, error) { return nil, nil }

type hidden struct{ F func() }

func (*hidden) MarshalText() ([]byte, error) { return nil, nil }

type list struct {
	Next *list
	V    any
}

func f(w io.Writer, c chan int, fn func(), h hidden) {
	json.Marshal(c)                       // want `trying to marshal unsupported type`
	json.Marshal(fn)                      // want `trying to marshal unsupported type`
	json.Marshal(chans{})                 // want `trying to marshal unsupported type`
	json.MarshalIndent(&nested{}, "", "") // want `trying to marshal unsupported type`
	json.NewEncoder(w).Encode(chans{})    // want `trying to marshal unsupported type`
	xml.Marshal(chans{})                  // want `trying to marshal unsupported type`
	xml.NewEncoder(w).Encode(fn)          // want `trying to marshal unsupported type`
	json.Marshal(skipped{})
	json.Marshal(custom{})
	json.Marshal(&h)
	json.Marshal(list{})
	json.Marshal(1)
}
