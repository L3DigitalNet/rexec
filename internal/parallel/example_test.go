package parallel

import "fmt"

// ExampleTransform shows the ordinary case: a recognized command form gets the
// job count spliced in at the end of the recognized prefix, not at the end of
// argv.
func ExampleTransform() {
	d := Transform([]string{"make", "test"}, 8, Options{AutoParallel: true})
	fmt.Println(d.Argv, d.Injected)
	// Output: [make -j 8 test] true
}

// ExampleTransform_explicit shows the precedence rule that makes automatic
// tuning safe to leave on: a concurrency option the caller supplied always wins,
// and the argv comes back untouched.
func ExampleTransform_explicit() {
	d := Transform([]string{"make", "-j4", "test"}, 8, Options{AutoParallel: true})
	fmt.Println(d.Argv, d.Injected)
	fmt.Println(d.Reason)
	// Output:
	// [make -j4 test] false
	// make: caller supplied explicit concurrency (-j4)
}

// ExampleTransform_unrecognized shows the conservative default. cargo has no
// adapter, so its argv passes through even though the command clearly could
// take a job count; guessing a flag for an unmodelled tool is how a build gets
// silently broken.
func ExampleTransform_unrecognized() {
	d := Transform([]string{"cargo", "build"}, 8, Options{AutoParallel: true})
	fmt.Println(d.Argv, d.Injected)
	fmt.Println(d.Reason)
	// Output:
	// [cargo build] false
	// no parallelism adapter for this command
}
