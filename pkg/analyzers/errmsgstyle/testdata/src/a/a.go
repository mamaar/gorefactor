package a

import (
	"errors"
	"fmt"
)

type Config struct{}

func (Config) Validate() {}

func Open() {}

func messages(err error, name string) []error {
	return []error{
		errors.New("plain message"),

		errors.New("Capitalized message"),            // want `error string is capitalized: start with a lower-case letter`
		errors.New("Unauthorized"),                   // want `is capitalized`
		fmt.Errorf("Écrire %s", name),                // want `is capitalized`
		errors.New("\x43apital in an escape"),        // want `is capitalized`
		errors.New("Open needs a path"),              // a function of this package
		errors.New("Config is empty"),                // a type of this package
		errors.New("Validate: no rules"),             // a method of this package
		errors.New("HTTP request refused"),           // an initialism
		errors.New("P256 is not supported"),          // a name with a digit
		errors.New("Sprintf(x) is wrong"),            // a call
		errors.New("Reader.read is not implemented"), // a qualified name

		errors.New("ends with a period."),      // want `error string ends with punctuation or a newline: drop it`
		errors.New("ends with an ellipsis..."), // want `ends with punctuation`
		errors.New("ends with a newline!\n"),   // want `ends with punctuation`
		errors.New(`raw "string".`),            // want `ends with punctuation`
		errors.New("ends in an escape\x2e"),    // want `ends with punctuation`
		errors.New("ends with a backslash \\n"),
		errors.New("!"), // want `ends with punctuation`
		errors.New("ends with a call()"),
		errors.New(""),

		fmt.Errorf("failed to open %s: %w", name, err),  // want `error string starts with "failed to": drop the prefix`
		fmt.Errorf("Failed to open %s: %w", name, err),  // want `starts with "failed to": drop the prefix`
		fmt.Errorf("failed to Open %s: %w", name, err),  // want `drop the prefix`
		fmt.Errorf("failed to Parse %s: %w", name, err), // want `drop the prefix`
		fmt.Errorf("failed to open "+name+": %w", err),  // want `drop the prefix`
		fmt.Errorf("failed to open: %w.", err),          // want `drop the prefix` `ends with punctuation`
		errors.New("failed to open"),                    // want `starts with "failed to": say what went wrong instead`
		fmt.Errorf("Failed to open %s", name),           // want `say what went wrong instead` `is capitalized`
		fmt.Errorf("failed to %w", err),                 // want `say what went wrong instead`
		errors.New("failed to " + name),                 // want `say what went wrong instead`
		errors.New("failed tomorrow"),

		errors.New("Concatenated " + name + " message."), // want `is capitalized` `ends with punctuation`
		errors.New(name + " Not at the start"),
		errors.New("Kept. " + name), //nolint:errmsgstyle // deliberate
		errors.New(name),
	}
}
