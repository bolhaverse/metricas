package main

import (
	"math"
	"strconv"
	"strings"
	"time"
)

// num is a value split for the tile: the number and its unit ("31,4" + "GB").
type num struct{ V, U string }

func (n num) String() string {
	if n.U == "" {
		return n.V
	}
	return n.V + " " + n.U
}

// decimal formats x with d decimals and the language's separators (pt: 1.234,5; en: 1,234.5).
func decimal(x float64, d int, lang string) string {
	s := strconv.FormatFloat(math.Abs(x), 'f', d, 64)
	intPart, frac, _ := strings.Cut(s, ".")
	var b strings.Builder
	for i, r := range intPart {
		if i > 0 && (len(intPart)-i)%3 == 0 {
			if lang == "pt" {
				b.WriteByte('.')
			} else {
				b.WriteByte(',')
			}
		}
		b.WriteRune(r)
	}
	out := b.String()
	if frac != "" {
		if lang == "pt" {
			out += "," + frac
		} else {
			out += "." + frac
		}
	}
	if x < 0 {
		out = "-" + out
	}
	return out
}

// short keeps one decimal below 100 and none above, without a useless ",0": 9,8 / 31,4 / 66 / 812.
func short(x float64, lang string) string {
	if x >= 99.95 {
		return decimal(math.Round(x), 0, lang)
	}
	s := decimal(math.Round(x*10)/10, 1, lang)
	return strings.TrimSuffix(strings.TrimSuffix(s, ",0"), ".0")
}

// fmtCount: 812 / 9,8 mil / 2,4 mi (pt), 812 / 9.8K / 2.4M (en).
func fmtCount(x float64, lang string) num {
	x = math.Round(x)
	k, m := "mil", "mi"
	if lang == "en" {
		k, m = "K", "M"
	}
	switch {
	case x < 1000:
		return num{decimal(x, 0, lang), ""}
	case x < 1e6:
		return num{short(x/1e3, lang), k}
	default:
		return num{short(x/1e6, lang), m}
	}
}

// fmtBytes in decimal units, as people read disk and plan sizes.
func fmtBytes(b float64, lang string) num {
	switch {
	case b < 1e9:
		return num{short(b/1e6, lang), "MB"}
	case b < 1e12:
		return num{short(b/1e9, lang), "GB"}
	default:
		return num{short(b/1e12, lang), "TB"}
	}
}

func fmtMbps(x float64, lang string) num {
	if x < 100 {
		return num{decimal(x, 1, lang), "Mbit/s"}
	}
	return num{decimal(math.Round(x), 0, lang), "Mbit/s"}
}

var weekdays = map[string][7]string{
	"pt": {"dom", "seg", "ter", "qua", "qui", "sex", "sáb"},
	"en": {"Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"},
}

// dayLabel: "seg 15" / "Mon 15".
func dayLabel(t time.Time, lang string) string {
	return weekdays[lang][t.Weekday()] + " " + strconv.Itoa(t.Day())
}

// dateLabel: "seg 15/11/2026" / "Mon 11/15/2026".
func dateLabel(t time.Time, lang string) string {
	if lang == "pt" {
		return weekdays[lang][t.Weekday()] + " " + t.Format("02/01/2006")
	}
	return weekdays[lang][t.Weekday()] + " " + t.Format("01/02/2006")
}

var months = map[string][12]string{
	"pt": {"jan", "fev", "mar", "abr", "mai", "jun", "jul", "ago", "set", "out", "nov", "dez"},
	"en": {"Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"},
}

// shortDate: "25/11" / "11/25".
func shortDate(t time.Time, lang string) string {
	if lang == "pt" {
		return t.Format("02/01")
	}
	return t.Format("01/02")
}

func monthLabel(t time.Time, lang string) string { return months[lang][t.Month()-1] }

// monthYear: "nov/2026" / "Nov 2026".
func monthYear(t time.Time, lang string) string {
	if lang == "pt" {
		return monthLabel(t, lang) + "/" + strconv.Itoa(t.Year())
	}
	return monthLabel(t, lang) + " " + strconv.Itoa(t.Year())
}

// periodKeys name the periods in the page's classes (p-h, p-w, p-m, p-y), in view order.
var periodKeys = [nPeriods]string{"h", "w", "m", "y"}

// val is a number of one period and the note under it.
type val struct {
	K string // period key
	num
	Sub string
}

// tile is one number box, with one value per period.
type tile struct {
	Label    string
	Hl, Live bool
	Vals     []val
}

// bar is one column of a chart; H is the height class (0-100, step 5).
type bar struct {
	Label, Value, Title string
	Tick, Show          bool // show the label under it, the value over it
	H                   int
	Now, Rec, None      bool
}

// chart is the columns of one period.
type chart struct {
	K, Note string // period key; "per day"
	N       int    // how many columns (class nN)
	Bars    []bar
}

// row is one line of a breakdown: label, hint, value and its share for the track (0-100).
type row struct {
	Label, Hint, Value string
	Pct                int
}

// list is a breakdown of one period.
type list struct {
	K    string
	Rows []row
}

type card struct {
	Label, Desc string
	Vals        []val
}

// square is one day of the calendar; Q is the step of the scale (0 = no data, 1-5).
type square struct {
	X, Y, Q int
	Title   string
}

type calText struct {
	X    int
	Text string
}

type calendar struct {
	W       int
	Months  []calText
	Squares []square
}

type monthRow struct {
	Label                                string
	Bytes, Reqs, Deliveries, Jobs, Speed string
}

type periodText struct{ K, Text string }

// metricsPage is the page's data in one language.
type metricsPage struct {
	Ready                  bool
	Updated, Next, Stale   string
	Ranges, Began          []periodText // the dates of each period; "the count began" where it starts later
	Tiles                  []tile
	TrafficChart, ReqChart []chart
	JobsChart, SpaceChart  []chart
	JobsNote               []periodText
	Dest, Who, Routes      []list
	Hit                    string // "84%" of the media served from the cache (today)
	Cards                  []card
	Calendar               calendar
	MonthRows              []monthRow
	Records                []tile
	Since                  string
	HasRoutes              bool
	Space                  []row // space used, from numeros; empty hides the card
}

// slotLabel names a column: "14h", "seg 15", "15/11", "nov".
func slotLabel(p int, s slot, lang, todayWord string) string {
	switch p {
	case pH:
		return strconv.Itoa(s.At.Hour()) + "h"
	case pW:
		if s.Current {
			return todayWord
		}
		return dayLabel(s.At, lang)
	case pM:
		return shortDate(s.At, lang)
	}
	return monthLabel(s.At, lang)
}

// slotTitle names a column in full, for the tooltip and the table read by screen readers.
func slotTitle(p int, s slot, lang string) string {
	switch p {
	case pH:
		return strconv.Itoa(s.At.Hour()) + "h"
	case pY:
		return monthYear(s.At, lang)
	}
	return dateLabel(s.At, lang)
}

// tickEvery spaces the labels so they fit under the columns.
var tickEvery = [nPeriods]int{3, 1, 5, 1}

func height(x, max float64) int {
	if max <= 0 || x <= 0 {
		return 0
	}
	return int(math.Min(math.Round(x/max*20), 20)) * 5
}

func slotBars(p int, slots []slot, has func(totals) bool, value func(totals) float64, f func(float64) string, lang string, T map[string]string) []bar {
	max, rec := 0.0, -1
	for i, s := range slots {
		if x := value(s.totals); has(s.totals) && x > max {
			max, rec = x, i
		}
	}
	out := make([]bar, len(slots))
	for i, s := range slots {
		b := bar{Label: slotLabel(p, s, lang, T["today"]), Title: slotTitle(p, s, lang), Tick: i%tickEvery[p] == 0, Now: s.Current}
		if !has(s.totals) {
			b.None, b.Value = true, T["nodata"]
		} else {
			x := value(s.totals)
			b.Value, b.H = f(x), height(x, max)
			b.Rec = i == rec && !s.Current
			b.Show = p == pW || i == rec
		}
		out[i] = b
	}
	return out
}

func charts(v *view, has func(totals) bool, value func(totals) float64, f func(float64) string, lang string, T map[string]string) []chart {
	var out []chart
	for i := range v.P {
		out = append(out, chart{periodKeys[i], T["per_"+periodKeys[i]], len(v.P[i].Slots), slotBars(i, v.P[i].Slots, has, value, f, lang, T)})
	}
	return out
}

// spaceCharts are the sizes over the month and the year, from two measures on.
func spaceCharts(v *view, lang string, T map[string]string) []chart {
	var out []chart
	for _, i := range []int{pM, pY} {
		pts := v.P[i].Space
		max, n, last := 0.0, 0, -1
		for j, p := range pts {
			max = math.Max(max, p.Bytes)
			if p.Bytes > 0 {
				n, last = n+1, j
			}
		}
		if n < 2 {
			continue
		}
		c := chart{K: periodKeys[i], Note: T["space_"+periodKeys[i]], N: len(pts)}
		for j, p := range pts {
			s := slot{At: p.At, Current: j == len(pts)-1}
			b := bar{Label: slotLabel(i, s, lang, T["today"]), Title: slotTitle(i, s, lang), Tick: j%tickEvery[i] == 0, Now: s.Current, Show: j == last}
			if p.Bytes == 0 {
				b.None, b.Value = true, T["nodata"]
			} else {
				b.Value, b.H = fmtBinary(int64(p.Bytes), lang).String(), height(p.Bytes, max)
			}
			c.Bars = append(c.Bars, b)
		}
		out = append(out, c)
	}
	return out
}

const calStep = 16

// buildCalendar lays the last 365 days out as weeks (columns, Monday on top).
func buildCalendar(days []calDay, lang string, T map[string]string) calendar {
	var c calendar
	if len(days) == 0 {
		return c
	}
	max := 0.0
	for _, d := range days {
		max = math.Max(max, d.Bytes)
	}
	row := (int(days[0].At.Weekday()) + 6) % 7
	x := 0
	for i, d := range days {
		s := square{X: x * calStep, Y: 18 + row*calStep, Title: dateLabel(d.At, lang) + ": " + T["nodata"]}
		if d.Has {
			s.Q, s.Title = 1, dateLabel(d.At, lang)+": "+fmtBytes(d.Bytes, lang).String()
			if max > 0 {
				s.Q = int(math.Max(1, math.Ceil(d.Bytes/max*5)))
			}
		}
		c.Squares = append(c.Squares, s)
		if d.At.Day() == 1 && i < len(days)-7 {
			c.Months = append(c.Months, calText{x * calStep, monthLabel(d.At, lang)})
		}
		if row++; row == 7 {
			row, x = 0, x+1
		}
	}
	c.W = (x + 1) * calStep
	return c
}

func share(part, whole float64) int {
	if whole <= 0 {
		return 0
	}
	p := math.Round(100 * part / whole)
	if math.IsNaN(p) || p < 0 {
		return 0
	}
	return int(math.Min(p, 100))
}

// change: "+6% que ontem até esta hora".
func change(p period, key string, T map[string]string) string {
	if !p.HasCmp {
		return ""
	}
	n := int(math.Round(p.Change * 100))
	w := strings.ReplaceAll(T["cmp"], "{d}", T["cmp_"+key])
	switch {
	case n == 0:
		return strings.ReplaceAll(T["cmp_same"], "{d}", T["cmp_"+key])
	case n > 0:
		return strings.ReplaceAll(w, "{p}", "+"+strconv.Itoa(n)+"%")
	}
	return strings.ReplaceAll(w, "{p}", "−"+strconv.Itoa(-n)+"%")
}

// buildPage turns the numbers into the page's text, in one language.
func buildPage(v *view, space []spaceItem, lang string, loc *time.Location, now time.Time) metricsPage {
	T := translations[lang]
	p := metricsPage{Ready: v != nil && v.Ready}
	if !p.Ready {
		return p
	}
	fill := func(key string, kv ...string) string { return strings.NewReplacer(kv...).Replace(T[key]) }
	through := v.Through.In(loc)
	p.Updated = fill("updated", "{t}", through.Format("15:04"))
	p.Next = fill("next", "{t}", through.Add(bucketSize+settle).Format("15:04"))
	if now.Sub(v.Through) > 45*time.Minute {
		p.Stale = T["stale"]
	}
	cnt := func(x float64) num { return fmtCount(x, lang) }
	byt := func(x float64) num { return fmtBytes(x, lang) }
	gb := func(x float64) string { return byt(x).String() }
	cs := func(x float64) string { return cnt(x).String() }

	since := localDay(v.Since.In(loc))
	for i := range v.P {
		k := periodKeys[i]
		r := ""
		switch i {
		case pH:
			r = fill("range_h", "{d}", dateLabel(v.Today, lang), "{t}", through.Format("15:04"))
		case pY:
			r = fill("range", "{a}", monthYear(v.P[i].From, lang), "{b}", monthYear(v.Today, lang))
		default:
			r = fill("range", "{a}", shortDate(v.P[i].From, lang), "{b}", shortDate(v.Today, lang))
		}
		p.Ranges = append(p.Ranges, periodText{k, r})
		if since.After(v.P[i].From) {
			p.Began = append(p.Began, periodText{k, fill("began", "{d}", dateLabel(since, lang))})
		}
	}

	// when: the hour today, the day and hour further back
	when := func(i int, t time.Time) string {
		t = t.In(loc)
		switch i {
		case pH:
			return fill("peak_h", "{t}", t.Format("15:04"))
		case pW:
			return fill("peak_w", "{d}", dayLabel(t, lang), "{t}", t.Format("15:04"))
		}
		return fill("peak_m", "{d}", dateLabel(t, lang), "{t}", t.Format("15:04"))
	}
	vals := func(f func(i int, pe period) val) []val {
		var out []val
		for i := range v.P {
			x := f(i, v.P[i])
			x.K = periodKeys[i]
			out = append(out, x)
		}
		return out
	}
	p.Tiles = []tile{
		{Label: T["t_bytes"], Hl: true, Vals: vals(func(i int, pe period) val {
			sub := change(pe, periodKeys[i], T)
			if sub == "" {
				sub = T["t_bytes_sub"]
			}
			return val{num: byt(pe.bytes()), Sub: sub}
		})},
		{Label: T["t_speed"], Vals: vals(func(i int, pe period) val {
			sub := ""
			if pe.PeakBytes > 0 {
				sub = fill("peak", "{v}", fmtMbps(pe.peakMbps(), lang).String(), "{w}", when(i, pe.PeakAt))
			}
			return val{num: fmtMbps(pe.avgMbps(), lang), Sub: sub}
		})},
		{Label: T["t_reqs"], Vals: vals(func(_ int, pe period) val { return val{num: cnt(pe.reqs()), Sub: T["t_reqs_sub"]} })},
		{Label: T["t_jobs"], Vals: vals(func(_ int, pe period) val { return val{num: cnt(pe.jobs()), Sub: T["t_jobs_sub"]} })},
	}
	if v.HasLive {
		p.Tiles = append(p.Tiles, tile{Label: T["t_live"], Live: true, Vals: vals(func(i int, pe period) val {
			if i == pH {
				return val{num: num{decimal(v.Live, 0, lang), ""}, Sub: T["t_live_sub"]}
			}
			sub := ""
			if pe.LiveMax > 0 {
				sub = fill("live_max", "{w}", when(i, pe.LiveAt.Add(bucketSize))) // read at the end of its bucket
			}
			return val{num: num{decimal(pe.LiveMax, 0, lang), ""}, Sub: sub}
		})})
	}

	p.TrafficChart = charts(v, totals.hasNet, totals.bytes, gb, lang, T)
	p.ReqChart = charts(v, totals.hasNet, totals.reqs, cs, lang, T)
	p.JobsChart = charts(v, totals.hasJobs, totals.jobs, cs, lang, T)
	for i := range v.P {
		if !v.JobsUntil.IsZero() && !v.P[i].From.After(v.JobsUntil) {
			p.JobsNote = append(p.JobsNote, periodText{periodKeys[i], fill("jobs_imported", "{d}", dateLabel(v.JobsUntil, lang))})
		}
	}

	lists := func(f func(period) []row) []list {
		var out []list
		for i := range v.P {
			out = append(out, list{periodKeys[i], f(v.P[i])})
		}
		return out
	}
	p.Dest = lists(func(pe period) []row {
		all := pe.bytes()
		mk := func(label, k string) row {
			x := pe.Sum[k]
			return row{T[label], T[label+"_hint"], gb(x) + " · " + strconv.Itoa(share(x, all)) + "%", share(x, all)}
		}
		return []row{mk("d_media", "bytes_media"), mk("d_web", "bytes_web"), mk("d_fed", "bytes_fed")}
	})
	p.Who = lists(func(pe period) []row {
		all := pe.reqs()
		mk := func(label, k string) row {
			return row{Label: T[label], Value: cs(pe.Sum[k]), Pct: share(pe.Sum[k], all)}
		}
		return []row{mk("w_media", "req_media"), mk("w_web", "req_web"), mk("w_fed", "req_fed"), mk("w_stream", "req_stream")}
	})
	p.Routes = lists(func(pe period) []row {
		var out []row
		for _, r := range pe.Routes {
			out = append(out, row{Label: r.Path, Value: fill("route_hits", "{n}", cs(r.Hits)), Pct: share(r.Hits, pe.Routes[0].Hits)})
		}
		p.HasRoutes = p.HasRoutes || len(out) > 0
		return out
	})
	if h := v.P[pH].hitPct(); h >= 0 {
		p.Hit = fill("hit", "{p}", strconv.Itoa(int(math.Round(h)))+"%")
	}
	for _, c := range []struct{ k, label string }{
		{"jobs_delivery", "c_delivery"}, {"jobs_received", "c_received"}, {"jobs_push", "c_push"}, {"jobs_links", "c_links"}, {"jobs_mail", "c_mail"},
	} {
		p.Cards = append(p.Cards, card{T[c.label], T[c.label+"_d"], vals(func(_ int, pe period) val { return val{num: cnt(pe.Sum[c.k])} })})
	}

	p.Calendar = buildCalendar(v.Calendar, lang, T)
	for _, m := range v.Months {
		r := monthRow{Label: monthYear(m.At, lang), Bytes: "–", Reqs: "–", Deliveries: "–", Jobs: "–", Speed: "–"}
		if m.Current {
			r.Label += " " + T["ongoing"]
		}
		if m.hasNet() {
			r.Bytes, r.Reqs, r.Speed = gb(m.bytes()), cs(m.reqs()), fmtMbps(m.peakMbps(), lang).String()
		}
		if x, ok := m.Sum["jobs_delivery"]; ok {
			r.Deliveries = cs(x)
		}
		if m.hasJobs() {
			r.Jobs = cs(m.jobs())
		}
		p.MonthRows = append(p.MonthRows, r)
	}

	rec := func(label string, n num, sub string) {
		p.Records = append(p.Records, tile{Label: T[label], Vals: []val{{num: n, Sub: sub}}})
	}
	if v.RecBytes.Value > 0 {
		rec("r_bytes", byt(v.RecBytes.Value), dateLabel(v.RecBytes.At, lang))
	}
	if v.RecSpeed.Value > 0 {
		at := v.RecSpeed.At.In(loc)
		rec("r_speed", fmtMbps(v.RecSpeed.Value, lang), dateLabel(at, lang)+" · "+at.Format("15:04"))
	}
	if v.RecDeliv.Value > 0 {
		rec("r_deliv", cnt(v.RecDeliv.Value), dateLabel(v.RecDeliv.At, lang))
	}
	if v.RecLive.Value > 0 {
		at := v.RecLive.At.Add(bucketSize).In(loc) // the gauge is read at the end of its bucket
		rec("r_live", num{decimal(v.RecLive.Value, 0, lang), ""}, dateLabel(at, lang)+" · "+at.Format("15:04"))
	}
	p.Since = fill("since", "{d}", dateLabel(since, lang))
	for _, it := range space {
		p.Space = append(p.Space, row{Label: T["sp_"+it.Key], Value: fmtBinary(it.Bytes, lang).String()})
	}
	p.SpaceChart = spaceCharts(v, lang, T)
	return p
}
