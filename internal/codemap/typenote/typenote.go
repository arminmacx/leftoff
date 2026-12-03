// Package typenote is the notation the code map writes types in: the
// extractor (in leftoff-index) records types as it reads a file, and the
// queries (in leftoff) resolve them later, across files. Its own package
// so that leftoff doesn't link the parsers.
//
//	T        the type, class, variable or function named T where it is used
//	pkg.T    T in an imported package or module
//	#Q       the class whose qualified name is Q, in this file (Python's self)
//	()X      what calling X gives (X written as T or pkg.T)
//
// followed by any number of steps: >f is its field f, >()m what its
// method m gives. "" means not known.
package typenote

const (
	Step   = ">"
	Call   = "()"
	InFile = "#"
)
