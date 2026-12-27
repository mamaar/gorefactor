package a

import "regexp"

func f(re *regexp.Regexp, b []byte, s string, n int) {
	re.FindAll(b, 0)                    // want `FindAll methods with n == 0`
	re.FindAllIndex(b, 0)               // want `FindAll methods with n == 0`
	re.FindAllString(s, 0)              // want `FindAll methods with n == 0`
	re.FindAllStringIndex(s, 0)         // want `FindAll methods with n == 0`
	re.FindAllStringSubmatch(s, 0)      // want `FindAll methods with n == 0`
	re.FindAllStringSubmatchIndex(s, 0) // want `FindAll methods with n == 0`
	re.FindAllSubmatch(b, 0)            // want `FindAll methods with n == 0`
	re.FindAllSubmatchIndex(b, 0)       // want `FindAll methods with n == 0`
	re.FindAll(b, -1)
	re.FindAllString(s, n)
}
