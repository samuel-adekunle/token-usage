package types

import (
	"fmt"
	"math"
	"strings"
	"time"
)

var monthShort = [12]string{
	"Jan", "Feb", "Mar", "Apr", "May", "Jun",
	"Jul", "Aug", "Sep", "Oct", "Nov", "Dec",
}

type ISOWeekParts struct {
	Year  int
	Week  int
	Key   string
	Short string
}

func GetISOWeekParts(dt time.Time) ISOWeekParts {
	year, week := dt.UTC().ISOWeek()
	wPad := fmt.Sprintf("%02d", week)
	return ISOWeekParts{
		Year:  year,
		Week:  week,
		Key:   fmt.Sprintf("%04d-W%s", year, wPad),
		Short: "W" + wPad,
	}
}

// GetPythonWeekday returns Monday=0 through Sunday=6 in UTC.
func GetPythonWeekday(dt time.Time) int {
	return (int(dt.UTC().Weekday()) + 6) % 7
}

func StartOfUTCDay(dt time.Time) time.Time {
	u := dt.UTC()
	return time.Date(u.Year(), u.Month(), u.Day(), 0, 0, 0, 0, time.UTC)
}

func StartOfISOWeekUTC(dt time.Time) time.Time {
	d := StartOfUTCDay(dt)
	return d.AddDate(0, 0, -GetPythonWeekday(d))
}

func AddUTCDays(dt time.Time, days int) time.Time {
	return StartOfUTCDay(dt).AddDate(0, 0, days)
}

func FormatDateRange(startD, endD time.Time) string {
	s := startD.UTC()
	e := endD.UTC()
	sMon := monthShort[s.Month()-1]
	eMon := monthShort[e.Month()-1]
	if s.Month() == e.Month() {
		return fmt.Sprintf("%s %d-%d", sMon, s.Day(), e.Day())
	}
	return fmt.Sprintf("%s %d-%s %d", sMon, s.Day(), eMon, e.Day())
}

func FormatDayLabel(dt time.Time) string {
	u := dt.UTC()
	return fmt.Sprintf("%s %d", monthShort[u.Month()-1], u.Day())
}

func FormatUTCISOSeconds(dt time.Time) string {
	return dt.UTC().Format("2006-01-02T15:04:05Z")
}

func FormatUTCDay(dt time.Time) string {
	return dt.UTC().Format("2006-01-02")
}

// RoundTo matches JavaScript Math.round(value * 10^decimals) / 10^decimals
// (half toward +Infinity) and normalizes -0 to 0.
func RoundTo(value float64, decimals int) float64 {
	factor := math.Pow10(decimals)
	rounded := math.Floor(value*factor + 0.5)
	res := rounded / factor
	if res == 0 {
		return 0
	}
	return res
}

func RoundInt(value float64) int64 {
	return int64(math.Floor(value + 0.5))
}

func CalcCacheHitPct(freshIn, cacheRead int64) float64 {
	denom := freshIn + cacheRead
	if denom <= 0 {
		return 0
	}
	return RoundTo(100.0*float64(cacheRead)/float64(denom), 2)
}

func CalcPricedPct(pricedTokens, totalTokens int64) float64 {
	if totalTokens <= 0 {
		return 0
	}
	return RoundTo(100.0*float64(pricedTokens)/float64(totalTokens), 2)
}

func FmtCompact(val float64) string {
	absVal := math.Abs(val)
	switch {
	case absVal >= 1e9:
		return fmt.Sprintf("%.2fB", val/1e9)
	case absVal >= 1e6:
		return fmt.Sprintf("%.1fM", val/1e6)
	case absVal >= 1e3:
		return fmt.Sprintf("%.1fK", val/1e3)
	default:
		return fmt.Sprintf("%d", RoundInt(val))
	}
}

func FmtInt(val int64) string {
	neg := val < 0
	if neg {
		val = -val
	}
	s := fmt.Sprintf("%d", val)
	if len(s) <= 3 {
		if neg {
			return "-" + s
		}
		return s
	}
	var b strings.Builder
	if neg {
		b.WriteByte('-')
	}
	rem := len(s) % 3
	if rem > 0 {
		b.WriteString(s[:rem])
		if len(s) > rem {
			b.WriteByte(',')
		}
	}
	for i := rem; i < len(s); i += 3 {
		if i > rem {
			b.WriteByte(',')
		}
		b.WriteString(s[i : i+3])
	}
	return b.String()
}

func FmtUsd(val float64) string {
	if val == 0 {
		return "$0.00"
	}
	neg := val < 0
	abs := math.Abs(val)
	rounded := fmt.Sprintf("%.2f", abs)
	parts := strings.SplitN(rounded, ".", 2)
	intPart := parts[0]
	var intVal int64
	fmt.Sscanf(intPart, "%d", &intVal)
	out := "$" + FmtInt(intVal) + "." + parts[1]
	if neg {
		return "-" + out
	}
	return out
}
