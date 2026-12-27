package a

type m map[string]int

func f(c bool) {
	var a map[string]int
	a["x"] = 1 // want `assignment to nil map`

	var b m
	println()
	b["x"]++ // want `assignment to nil map`

	var d map[string]int
	if c {
		d = map[string]int{}
	}
	d["x"] = 1

	var e map[string]int
	fill(&e)
	e["x"] = 1

	var g map[string]int = map[string]int{}
	g["x"] = 1

	var h map[string]int
	_ = h["x"]

	var i map[string]int
	set := func() { i = m{} }
	set()
	i["x"] = 1

	var j map[string]int
	if c {
		j["x"] = 1 // want `assignment to nil map`
	}

}

func k(c bool) {
	var k map[string]int
loop:
	if c {
		k["x"] = 1
	}
	k = m{}
	c = !c
	goto loop
}

func fill(p *map[string]int) { *p = m{} }

type lazy map[string]int

func (l *lazy) alloc() { *l = lazy{} }

func (l lazy) len() int { return len(l) }

func set() {
	var a lazy
	a.alloc()
	a["x"] = 1

	var b lazy
	b.len()
	b["x"] = 1 // want `assignment to nil map`
}
