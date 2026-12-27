package a

import "time"

type Alias = time.Duration

type named time.Duration

type config struct{ timeout time.Duration }

const untyped = 5

const typed time.Duration = 5

func shifts(n int) {
	_ = time.Duration(1<<uint(n)) * time.Second
	_ = (1 << n) * 5 * time.Millisecond
}

func products(d, e time.Duration, p *time.Duration, ds []time.Duration, c config, n int, x float64, a Alias, m named) {
	_ = d * e                             // want `multiplication of durations`
	_ = d * time.Second                   // want `multiplication of durations`
	_ = c.timeout * *p                    // want `multiplication of durations`
	_ = ds[0] * ds[1]                     // want `multiplication of durations`
	_ = d * typed                         // want `multiplication of durations`
	_ = (d + e) * time.Second             // want `multiplication of durations`
	_ = d * (e + 1)                       // want `multiplication of durations`
	_ = time.Duration(d) * time.Second    // want `multiplication of durations`
	_ = 2 * time.Second * time.Second     // want `multiplication of durations`
	_ = d * (5 * time.Second)             // want `multiplication of durations`
	_ = a * a                             // want `multiplication of durations`
	_ = d * (time.Duration(n) + e)        // want `multiplication of durations`
	d *= time.Second                      // want `multiplication of durations`
	_ = d * time.Duration(n) * time.Second // want `multiplication of durations`

	// One side is a plain count.
	_ = 5 * time.Second
	_ = d * untyped
	_ = d * (60 * 60)
	_ = d * -1
	_ = time.Duration(n) * time.Second
	_ = time.Duration(x*float64(d)) * d
	_ = d * (time.Duration(n) * 2)
	_ = d * -time.Duration(n)
	d *= 2
	d *= time.Duration(n)

	_ = m * m
	_ = d + e
}
