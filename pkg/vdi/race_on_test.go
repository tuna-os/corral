//go:build race

package vdi

// The race detector makes the random tests many times slower, and they run one
// command at a time, so it finds little there. CI runs all seeds without it.
const seedsDivisor = 3
