package a

// Recieve takes a mail. // want "misspelling of `Receive`"
func Recieve() {} // want "misspelling of `Receive`"

var seperate_values = "occured" // want "of `separate`" "of `occurred`"

/*
The SEPERATOR is here. */ // want "of `SEPARATOR`"

// Only whole words in one of the usual cases count: GetRecieved, rEcieve,
// recieveFrom, and words that merely hold one, as précieve does.
var other = 0

// It's the définition of nothing: ok.
var last = "teh" // want "of `the`"
