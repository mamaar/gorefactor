package a

import (
	"encoding/json"
	"encoding/xml"
)

type S struct{}

type j struct {
	A int     `json:",omitemtpy"`            // want `unknown JSON option "omitemtpy"`
	B []int   `json:",string"`               // want `the JSON string option only applies to fields of type string, floating point, integer or bool`
	C S       `json:"c,string"`              // want `the JSON string option only applies`
	D int     `json:"d,omitempty,omitempty"` // want `duplicate JSON option "omitempty"`
	E int     `json:",string"`
	F *bool   `json:",string"`
	G string  `json:"g,omitzero,string"`
	H int     `json:"-"`
	I int     `json:"-,"`
	J S       `json:",inline"`
	K S       `json:",unknown"`
	L float64 `json:",format:nonfinite,case:ignore"`
	M int     `json:""`
	N S       `yaml:",whatever"`
}

type x struct {
	XMLName xml.Name `xml:"x,attr"`              // want `invalid XML tag`
	A       int      `xml:"a,attr,chardata"`     // want `invalid XML tag`
	B       int      `xml:",chardata,omitempty"` // want `invalid XML tag`
	C       int      `xml:"c>d,attr"`            // want `invalid XML tag`
	D       int      `xml:",foo"`                // want `invalid XML tag`
	E       int      `xml:"name,comment"`        // want `invalid XML tag`
	F       int      `xml:"f,attr"`
	G       int      `xml:",any,attr"`
	H       int      `xml:"h>i,omitempty"`
	I       int      `xml:",chardata"`
	J       int      `xml:",innerxml"`
	K       int      `xml:",any"`
	L       int      `xml:"l,attr,omitempty"`
	M       int      `xml:"-"`
	N       int      `xml:",cdata"`
	O       int      `xml:"ns o"`
}

// The other package's tags are tried in its own tests.
var _ = json.Valid

type omitted struct {
	XMLName xml.Name `xml:"foo,omitempty"`
}

type anyName struct {
	XMLName xml.Name `xml:",any"` // want `invalid XML tag`
}
