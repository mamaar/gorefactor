package a

func (x InTests) Two() {} // want `receiver x of InTests.Two should be i`

func (x InTests) Three() {} // want `receiver x of InTests.Three should be i`

type onlyInTests struct{}

func (o onlyInTests) One() {}

func (x onlyInTests) Two() {} // want `receiver x of onlyInTests.Two should be o`
