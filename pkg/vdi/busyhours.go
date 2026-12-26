package vdi

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata" // the image of corral web has no time zones
)

// BusyHours give a pool that scales a higher minimum for some hours of the week, so
// that the desktops are there before the people are. It is the minimum and not the
// number of ready desktops: with more ready ones, each person who comes would have the
// pool make another one, long after all are there.
type BusyHours struct {
	// When is the days, the hours and the time zone, such as
	// "mon-fri 07:00-10:00 Europe/Berlin".
	When string `json:"when"`
	// Min is the fewest desktops in these hours.
	Min int `json:"min"`
}

func (h BusyHours) String() string { return fmt.Sprintf("at least %d %s", h.Min, h.When) }

var weekdays = []string{"sun", "mon", "tue", "wed", "thu", "fri", "sat"}

var errBusyHours = errors.New(`want days, hours and a time zone, such as "mon-fri 07:00-10:00 Europe/Berlin"`)

// busyWindow is a When that was read.
type busyWindow struct {
	days     [7]bool
	from, to int // minutes since midnight. to is the next day if it is not after from
	zone     *time.Location
}

func parseBusyHours(when string) (w busyWindow, err error) {
	fields := strings.Fields(when)
	if len(fields) != 3 {
		return w, fmt.Errorf("busy hours %q: %w", when, errBusyHours)
	}
	for part := range strings.SplitSeq(strings.ToLower(fields[0]), ",") {
		first, last, isRange := strings.Cut(part, "-")
		if !isRange {
			last = first
		}
		if part == "daily" {
			first, last = "sun", "sat"
		}
		day, end := slices.Index(weekdays, first), slices.Index(weekdays, last)
		if day < 0 || end < 0 {
			return w, fmt.Errorf("busy hours %q: %q are no days: %w", when, part, errBusyHours)
		}
		for ; day != end; day = (day + 1) % 7 { // sat-mon goes over the end of the week
			w.days[day] = true
		}
		w.days[end] = true
	}
	from, to, _ := strings.Cut(fields[1], "-")
	var ok, ok2 bool
	w.from, ok = minuteOfDay(from)
	w.to, ok2 = minuteOfDay(to)
	if !ok || !ok2 || w.from == w.to || w.from == 24*60 {
		return w, fmt.Errorf("busy hours %q: %q are no hours: %w", when, fields[1], errBusyHours)
	}
	// The zone of this machine is not that of the broker.
	if fields[2] == "Local" {
		return w, fmt.Errorf("busy hours %q: name the time zone: %w", when, errBusyHours)
	}
	if w.zone, err = time.LoadLocation(fields[2]); err != nil {
		return w, fmt.Errorf("busy hours %q: %w: %w", when, err, errBusyHours)
	}
	return w, nil
}

// minuteOfDay reads 00:00 to 24:00.
func minuteOfDay(s string) (int, bool) {
	h, m, _ := strings.Cut(s, ":")
	hour, err := strconv.ParseUint(h, 10, 8)
	minute, err2 := strconv.ParseUint(m, 10, 8)
	at := int(hour*60 + minute)
	return at, err == nil && err2 == nil && len(h) == 2 && len(m) == 2 && minute < 60 && at <= 24*60
}

// holds goes by the clock on the wall of the zone, also on the days when it changes.
func (w busyWindow) holds(at time.Time) bool {
	at = at.In(w.zone)
	minute, day := at.Hour()*60+at.Minute(), int(at.Weekday())
	if w.from < w.to {
		return w.days[day] && w.from <= minute && minute < w.to
	}
	return w.days[day] && minute >= w.from || w.days[(day+6)%7] && minute < w.to
}

// at is the rule at a time: in the busy hours, their minimum is the minimum.
func (r ScaleRule) at(now time.Time) (ScaleRule, error) {
	if r.Busy == (BusyHours{}) {
		return r, nil
	}
	w, err := parseBusyHours(r.Busy.When)
	if err != nil {
		return r, err
	}
	if w.holds(now) {
		r.Min = max(r.Min, r.Busy.Min)
	} else {
		r.Busy = BusyHours{}
	}
	return r, nil
}
