package a

import (
	"encoding/json"
	"encoding/xml"
	"io"
	"time"
)

type private struct{ a, b int }

type public struct{ A int }

type empty struct{}

type custom struct{ a int }

func (custom) MarshalJSON() ([]byte, error)  { return nil, nil }
func (*custom) UnmarshalJSON(b []byte) error { return nil }

type embeds struct{ time.Time }

type inner struct{ A int }

type promotes struct{ inner }

type named struct{ XMLName xml.Name }

func f(r io.Reader, w io.Writer, b []byte) {
	var p private

	json.Marshal(p)               // want `struct type 'a.private' doesn't have any exported fields`
	json.Marshal(&p)              // want `doesn't have any exported fields`
	json.Unmarshal(b, &p)         // want `doesn't have any exported fields`
	json.NewEncoder(w).Encode(p)  // want `doesn't have any exported fields`
	json.NewDecoder(r).Decode(&p) // want `doesn't have any exported fields`
	xml.Marshal(p)                // want `doesn't have any exported fields`
	xml.Unmarshal(b, &p)          // want `doesn't have any exported fields`
	json.Marshal(public{})
	json.Marshal(empty{})
	json.Marshal(&custom{})
	json.Unmarshal(b, &custom{})
	json.Marshal(embeds{})
	json.Marshal(promotes{})
	xml.Marshal(named{})
	json.Marshal([]private{})
}
