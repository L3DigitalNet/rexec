package shell

import "fmt"

// ExampleQuote shows the three outcomes a caller needs to predict: a provably
// inert word passes through untouched, anything else is single-quoted, and the
// empty string becomes a quote pair rather than vanishing and shifting the
// arguments after it.
func ExampleQuote() {
	fmt.Println(Quote("build"))
	fmt.Println(Quote("two words"))
	fmt.Println(Quote("it's"))
	fmt.Printf("%q\n", Quote(""))
	// Output:
	// build
	// 'two words'
	// 'it'\''s'
	// "''"
}

// ExampleQuoteCommand shows that argument boundaries survive encoding: the
// remote shell parses the result back into exactly the original argv.
//
// Note that "-r" is quoted even though every byte in it is inert. A leading
// hyphen is excluded from the allow-list so that an argument can never be
// re-read as an option by whatever utility the remote shell hands it to.
func ExampleQuoteCommand() {
	fmt.Println(QuoteCommand([]string{"grep", "-r", "hello world", "./src"}))
	// Output: grep '-r' 'hello world' ./src
}
