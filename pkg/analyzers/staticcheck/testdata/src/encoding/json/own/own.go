package own

type bad struct {
	A []int `json:",string"`
	B int   `json:",whatever"`
}
