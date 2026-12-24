// Package disktest gives a test a small file system of its own, to fill it
// up or make it read-only.
package disktest

// Env marks the test binary re-executed by OnOwnDisk. A TestMain that looks
// for leaked goroutines must not in that process: a node with a full disk
// leaves its store open.
const Env = "OBIE_TEST_OWN_DISK"
