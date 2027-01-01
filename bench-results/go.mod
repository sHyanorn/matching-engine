// The measurements are a module of their own, so that who takes the package
// book does not download them (D186).
module github.com/sHyanorn/matching-engine/bench-results

go 1.27.5

replace github.com/sHyanorn/matching-engine => ../

require (
	github.com/coder/websocket v1.8.15
	github.com/sHyanorn/matching-engine v0.0.0-00010101000000-000000000000
	golang.org/x/sys v0.35.0
)
