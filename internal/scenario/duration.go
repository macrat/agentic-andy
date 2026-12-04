package scenario

import (
	"fmt"
	"regexp"
	"strconv"
	"time"
)

// Duration は ISO 8601 の期間(例: P3D, PT1H30M)。年・月・日は UTC の暦で数える。
type Duration struct {
	Years, Months, Days int
	Clock               time.Duration
	text                string
}

var durationRe = regexp.MustCompile(`^P(?:(\d+)Y)?(?:(\d+)M)?(?:(\d+)W)?(?:(\d+)D)?(?:T(?:(\d+)H)?(?:(\d+)M)?(?:(\d+(?:\.\d+)?)S)?)?$`)

// ParseDuration は ISO 8601 の期間を読む。
func ParseDuration(s string) (Duration, error) {
	m := durationRe.FindStringSubmatch(s)
	if m == nil || s == "P" || s[len(s)-1] == 'T' {
		return Duration{}, fmt.Errorf("ISO 8601 の期間ではありません: %q", s)
	}
	n := func(i int) int {
		v, _ := strconv.Atoi(m[i])
		return v
	}
	seconds, _ := strconv.ParseFloat(m[7], 64)
	return Duration{
		Years:  n(1),
		Months: n(2),
		Days:   n(3)*7 + n(4),
		Clock:  time.Duration(n(5))*time.Hour + time.Duration(n(6))*time.Minute + time.Duration(seconds*float64(time.Second)),
		text:   s,
	}, nil
}

// After は t から期間だけ後の時刻を返す。
func (d Duration) After(t time.Time) time.Time {
	return t.UTC().AddDate(d.Years, d.Months, d.Days).Add(d.Clock)
}

func (d Duration) String() string { return d.text }
