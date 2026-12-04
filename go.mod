module github.com/semyonfox/seol

go 1.26.0

// 1.26.11 fixes GO-2026-6859, an HTTP/1 server crash through MaxBytesReader,
// which every upload uses.
toolchain go1.26.11

require (
	github.com/gofrs/flock v0.13.2
	golang.org/x/net v0.63.0
	modernc.org/sqlite v1.64.0
)

require (
	github.com/dustin/go-humanize v1.1.0 // indirect
	github.com/google/uuid v1.6.0 // indirect
	github.com/mattn/go-isatty v0.0.24 // indirect
	github.com/ncruces/go-strftime v1.2.0 // indirect
	github.com/remyoudompheng/bigfft v0.0.0-20230129092748-24d4a6f8daec // indirect
	golang.org/x/sys v0.50.0 // indirect
	modernc.org/libc v1.82.14 // indirect
	modernc.org/mathutil v1.7.1 // indirect
	modernc.org/memory v1.13.1 // indirect
)
