package types

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
)

var sizePattern = regexp.MustCompile(`^([0-9]+(?:\.[0-9]+)?)([KMGT]?)(?:I?B|I)?$`)

// ParseSize reads the disk sizes Corral takes, in bytes: 20G, 20Gi, 20480M,
// 1.5T. Every unit is binary, as it is for qemu-img.
func ParseSize(s string) (int64, error) {
	match := sizePattern.FindStringSubmatch(strings.ToUpper(strings.TrimSpace(s)))
	if match == nil {
		return 0, fmt.Errorf("%q is not a size like 20G", s)
	}
	number, err := strconv.ParseFloat(match[1], 64)
	if err != nil {
		return 0, fmt.Errorf("%q is not a size like 20G", s)
	}
	unit := map[string]float64{"": 1, "K": 1 << 10, "M": 1 << 20, "G": 1 << 30, "T": 1 << 40}[match[2]]
	bytes := math.Ceil(number * unit)
	if bytes < 1 || bytes >= math.MaxInt64 {
		return 0, fmt.Errorf("%q is not a size like 20G", s)
	}
	return int64(bytes), nil
}
