//go:build windows

package hc

func testProcessAlive(pid int) bool {
	return false
}
