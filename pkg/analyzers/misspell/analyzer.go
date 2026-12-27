// Package misspell finds common typos of English words.
package misspell

import (
	"bytes"
	"fmt"
	"iter"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/tools/go/analysis"
)

// Analyzer reports the words of a file, in code, strings and comments alike,
// that are on a short list of common typos.
var Analyzer = &analysis.Analyzer{
	Name: "misspell",
	Doc:  "detects commonly misspelled English words",
	Run:  run,
}

// typos maps a misspelling to the word meant. It is a short list, not a
// dictionary, and leaves out what is also a word, such as "dependant".
//
//nolint:misspell // the list itself
var typos = pairs(`
	absense absence accomodate accommodate accomodation accommodation
	accross across acheive achieve acheived achieved acknowlege acknowledge
	aquire acquire aquired acquired adress address adresses addresses
	agressive aggressive algoritm algorithm algoritms algorithms
	apparant apparent apparantly apparently arbitary arbitrary
	arguement argument arguements arguments asynchonous asynchronous
	attatch attach availabe available availible available
	begining beginning beleive believe catagory category
	charachter character charachters characters commited committed
	commiting committing compatability compatibility compatable compatible
	completly completely concious conscious consistant consistent
	contruct construct convertion conversion correponding corresponding
	curently currently decendant descendant dependancy dependency
	desciption description destory destroy
	diffrent different dissapear disappear enviroment environment
	enviroments environments equivelant equivalent existance existence
	existant existent explicitely explicitly foward forward
	fucntion function funtion function gaurantee guarantee
	greatful grateful guarentee guarantee happend happened
	heirarchy hierarchy identifer identifier identifers identifiers
	immediatly immediately implemenation implementation
	implmentation implementation incompatable incompatible
	independant independent indentifier identifier infomation information
	initalize initialize initalized initialized inital initial
	intepretation interpretation interupt interrupt
	langauge language lenght length libary library maintainance maintenance
	managment management mispelled misspelled neccessary necessary
	neccesary necessary noticable noticeable occassion occasion
	occured occurred occurence occurrence occuring occurring
	overriden overridden paramater parameter paramaters parameters
	paramter parameter paramters parameters peice piece persistant persistent
	posible possible preceeding preceding prefered preferred
	priviledge privilege probaly probably propogate propagate
	recieve receive recieved received reciever receiver
	recieves receives recomend recommend recomended recommended
	refered referred refering referring refrence reference
	reponse response requried required resouce resource
	responsability responsibility retreive retrieve retreived retrieved
	retun return returnes returns seperate separate seperated separated
	seperately separately seperator separator similiar similar
	sucess success sucessful successful sucessfully successfully
	succesful successful succesfully successfully
	supress suppress suprise surprise teh the thier their threshhold threshold
	tommorow tomorrow transfered transferred truely truly
	unecessary unnecessary unneccessary unnecessary untill until
	usefull useful writting writing
`)

func pairs(list string) map[string]string {
	words := strings.Fields(list)
	m := make(map[string]string, len(words)/2)

	for i := 0; i < len(words); i += 2 {
		m[words[i]] = words[i+1]
	}

	return m
}

func run(pass *analysis.Pass) (any, error) {
	for _, file := range pass.Files {
		tf := pass.Fset.File(file.FileStart)

		content, err := pass.ReadFile(tf.Name())
		if err != nil {
			return nil, fmt.Errorf("misspell: %w", err)
		}

		for offset, word := range words(content) {
			meant, ok := correction(word)
			if ok {
				pass.Reportf(tf.Pos(offset), "`%s` is a misspelling of `%s`", word, meant)
			}
		}
	}

	return nil, nil //nolint:nilnil // an analyzer without a result
}

// words yields each run of letters in content with its offset.
func words(content []byte) iter.Seq2[int, string] {
	other := func(r rune) bool { return !unicode.IsLetter(r) }

	return func(yield func(int, string) bool) {
		for offset := 0; offset < len(content); {
			rest := content[offset:]

			end := bytes.IndexFunc(rest, other)
			if end < 0 {
				end = len(rest)
			}

			if end == 0 {
				_, size := utf8.DecodeRune(rest)
				offset += size

				continue
			}

			if !yield(offset, string(rest[:end])) {
				return
			}

			offset += end
		}
	}
}

// correction returns the word meant by word, written in the same case: lower,
// capitalized or upper. Other cases are names of something else.
func correction(word string) (string, bool) {
	lower := strings.ToLower(word)

	meant, ok := typos[lower]
	if !ok {
		return "", false
	}

	switch word {
	case lower:
		return meant, true
	case strings.ToUpper(lower):
		return strings.ToUpper(meant), true
	case strings.ToUpper(lower[:1]) + lower[1:]:
		return strings.ToUpper(meant[:1]) + meant[1:], true
	}

	return "", false
}
