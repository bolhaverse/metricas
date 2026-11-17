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

// tile is one number box. Week is empty for a value that has no period (connected now).
type tile struct {
	Label, Sub, SubWeek string
	Today, Week         num
	Hl, Live, Periodic  bool
}

// bar is one day in a 7-day chart; H is the height class (0-100, step 5).
type bar struct {
	Label, Value string
	H            int
	Today, Rec   bool
}

// row is one line of a breakdown: label, hint, value and its share for the track (0-100).
type row struct {
	Label, Hint, Value string
	Pct                int
}

type card struct {
	Label, Desc string
	Today, Week num
}

// metricsPage is the page's data in one language.
type metricsPage struct {
	Ready                      bool
	Updated, Next, Stale       string
	Tiles                      []tile
	TrafficBars, ReqBars, Jobs []bar
	DestToday, DestWeek        []row
	WhoToday, WhoWeek          []row
	Hit                        string // "84%" of the media served from the cache (today)
	Cards                      []card
	Records                    []tile
	Since                      string
	RoutesToday, RoutesWeek    []row // the busiest route shapes; Label is the shape
	Space                      []row // space used, from numeros; empty hides the card
}

func bars(days []day, val func(totals) float64, f func(float64) string, lang, todayWord string) []bar {
	max, rec := 0.0, -1
	for i, d := range days {
		if x := val(d.totals); x > max {
			max, rec = x, i
		}
	}
	out := make([]bar, len(days))
	for i, d := range days {
		if !d.Has {
			label := dayLabel(d.Date, lang)
			out[i] = bar{Label: label, Value: "–"}
			continue
		}
		x := val(d.totals)
		h := 0
		if max > 0 && x > 0 {
			h = int(math.Min(math.Round(x/max*20), 20)) * 5
		}
		label := dayLabel(d.Date, lang)
		if i == len(days)-1 {
			label = todayWord
		}
		out[i] = bar{Label: label, Value: f(x), H: h, Today: i == len(days)-1, Rec: i == rec && i != len(days)-1 && x > 0}
	}
	return out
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

// buildPage turns the numbers into the page's text, in one language.
func buildPage(v *view, space []spaceItem, lang string, loc *time.Location, now time.Time) metricsPage {
	T := translations[lang]
	p := metricsPage{Ready: v != nil && v.Ready}
	if !p.Ready {
		return p
	}
	through := v.Through.In(loc)
	p.Updated = strings.ReplaceAll(T["updated"], "{t}", through.Format("15:04"))
	p.Next = strings.ReplaceAll(T["next"], "{t}", through.Add(bucketSize+settle).Format("15:04"))
	if now.Sub(v.Through) > 45*time.Minute {
		p.Stale = T["stale"]
	}
	cnt := func(x float64) num { return fmtCount(x, lang) }
	byt := func(x float64) num { return fmtBytes(x, lang) }
	peak := func(t totals, key string) string {
		if t.PeakBytes == 0 {
			return ""
		}
		w := T[key]
		w = strings.ReplaceAll(w, "{v}", fmtMbps(t.peakMbps(), lang).String())
		w = strings.ReplaceAll(w, "{t}", t.PeakAt.In(loc).Format("15:04"))
		return strings.ReplaceAll(w, "{d}", dayLabel(t.PeakAt.In(loc), lang))
	}
	p.Tiles = []tile{
		{Label: T["t_bytes"], Today: byt(v.Today.bytes()), Week: byt(v.Week.bytes()), Sub: T["t_bytes_sub"], Hl: true, Periodic: true},
		{Label: T["t_speed"], Today: fmtMbps(v.Today.avgMbps(), lang), Week: fmtMbps(v.Week.avgMbps(), lang), Sub: peak(v.Today, "peak_today"), SubWeek: peak(v.Week, "peak_week"), Periodic: true},
		{Label: T["t_reqs"], Today: cnt(v.Today.reqs()), Week: cnt(v.Week.reqs()), Sub: T["t_reqs_sub"], Periodic: true},
		{Label: T["t_jobs"], Today: cnt(v.Today.Sum["jobs_total"]), Week: cnt(v.Week.Sum["jobs_total"]), Sub: T["t_jobs_sub"], Periodic: true},
	}
	if v.HasLive {
		p.Tiles = append(p.Tiles, tile{Label: T["t_live"], Today: num{decimal(v.Live, 0, lang), ""}, Sub: T["t_live_sub"], Live: true})
	}

	gb := func(x float64) string { return byt(x).String() }
	cs := func(x float64) string { return cnt(x).String() }
	p.TrafficBars = bars(v.Days, totals.bytes, gb, lang, T["today"])
	p.ReqBars = bars(v.Days, totals.reqs, cs, lang, T["today"])
	p.Jobs = bars(v.Days, func(t totals) float64 { return t.Sum["jobs_total"] }, cs, lang, T["today"])

	dest := func(t totals) []row {
		all := t.bytes()
		mk := func(label, hint, k string) row {
			x := t.Sum[k]
			return row{T[label], T[hint], byt(x).String() + " · " + strconv.Itoa(share(x, all)) + "%", share(x, all)}
		}
		return []row{mk("d_media", "d_media_hint", "bytes_media"), mk("d_web", "d_web_hint", "bytes_web"), mk("d_fed", "d_fed_hint", "bytes_fed")}
	}
	p.DestToday, p.DestWeek = dest(v.Today), dest(v.Week)
	who := func(t totals) []row {
		all := t.reqs()
		mk := func(label, k string) row {
			x := t.Sum[k]
			return row{Label: T[label], Value: cnt(x).String(), Pct: share(x, all)}
		}
		return []row{mk("w_media", "req_media"), mk("w_web", "req_web"), mk("w_fed", "req_fed"), mk("w_stream", "req_stream")}
	}
	p.WhoToday, p.WhoWeek = who(v.Today), who(v.Week)
	if h := v.Today.hitPct(); h >= 0 {
		p.Hit = strings.ReplaceAll(T["hit"], "{p}", strconv.Itoa(int(math.Round(h)))+"%")
	}

	for _, c := range []struct{ k, label, desc string }{
		{"jobs_delivery", "c_delivery", "c_delivery_d"},
		{"jobs_received", "c_received", "c_received_d"},
		{"jobs_push", "c_push", "c_push_d"},
		{"jobs_links", "c_links", "c_links_d"},
		{"jobs_mail", "c_mail", "c_mail_d"},
	} {
		p.Cards = append(p.Cards, card{T[c.label], T[c.desc], cnt(v.Today.Sum[c.k]), cnt(v.Week.Sum[c.k])})
	}

	if v.RecBytes.Value > 0 {
		p.Records = append(p.Records, tile{Label: T["r_bytes"], Today: byt(v.RecBytes.Value), Sub: dateLabel(v.RecBytes.At, lang)})
	}
	if v.RecSpeed.Value > 0 {
		at := v.RecSpeed.At.In(loc)
		p.Records = append(p.Records, tile{Label: T["r_speed"], Today: fmtMbps(v.RecSpeed.Value, lang), Sub: dateLabel(at, lang) + " · " + at.Format("15:04")})
	}
	if v.RecDeliv.Value > 0 {
		p.Records = append(p.Records, tile{Label: T["r_deliv"], Today: cnt(v.RecDeliv.Value), Sub: dateLabel(v.RecDeliv.At, lang)})
	}
	if v.RecLive.Value > 0 {
		at := v.RecLive.At.Add(bucketSize).In(loc) // the gauge is read at the end of its bucket
		p.Records = append(p.Records, tile{Label: T["r_live"], Today: num{decimal(v.RecLive.Value, 0, lang), ""}, Sub: dateLabel(at, lang) + " · " + at.Format("15:04")})
	}
	p.Since = strings.ReplaceAll(T["since"], "{d}", dateLabel(v.Since.In(loc), lang))

	routes := func(rs []rankedRoute) []row {
		var out []row
		for _, r := range rs {
			out = append(out, row{Label: r.Path, Value: strings.ReplaceAll(T["route_hits"], "{n}", cnt(r.Hits).String()), Pct: share(r.Hits, rs[0].Hits)})
		}
		return out
	}
	p.RoutesToday, p.RoutesWeek = routes(v.RoutesToday), routes(v.RoutesWeek)
	for _, it := range space {
		p.Space = append(p.Space, row{Label: T["sp_"+it.Key], Value: fmtBinary(it.Bytes, lang).String()})
	}
	return p
}
