//go:build !linux

package embed

// dropPages does nothing here (not measured on Windows or macOS). The
// spare model's pages are clean pages of the program file there too,
// which the system can take back on its own when it needs memory.
func dropPages([]byte) {}
