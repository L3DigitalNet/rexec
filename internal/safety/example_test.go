package safety

import "fmt"

// ExampleValidateUnderRoot shows the containment contract that guards every
// destructive remote operation.
//
// Traversal is rejected after resolution rather than by scanning the input for
// "..", so an indirect escape such as "workspaces/../../etc" is caught just as a
// literal one would be. The root itself is rejected too: "strictly below" is
// what stops an unset identifier from expanding into an operation on the root.
func ExampleValidateUnderRoot() {
	p, err := ValidateUnderRoot("/srv/rexec", "workspaces/demo")
	fmt.Println(p, err)

	_, err = ValidateUnderRoot("/srv/rexec", "workspaces/../../etc")
	fmt.Println(err)

	_, err = ValidateUnderRoot("/srv/rexec", "/srv/rexec")
	fmt.Println(err)

	// Output:
	// /srv/rexec/workspaces/demo <nil>
	// "workspaces/../../etc" is not inside "/srv/rexec": path escapes root
	// "/srv/rexec" is not inside "/srv/rexec": path escapes root
}

// ExampleValidateRelativeArtifact shows the --pull path rule: artifact paths are
// always relative to the remote workspace, so an absolute path is a caller error
// rather than something to resolve.
func ExampleValidateRelativeArtifact() {
	p, err := ValidateRelativeArtifact("reports/./coverage.xml")
	fmt.Println(p, err)

	_, err = ValidateRelativeArtifact("/etc/passwd")
	fmt.Println(err)

	// Output:
	// reports/coverage.xml <nil>
	// artifact path "/etc/passwd" must be relative: path escapes root
}
