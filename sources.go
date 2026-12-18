package main

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Row is a single label/value line inside a card. An empty Label renders
// Value across the full card width (for prose or checklist items).
type Row struct {
	Label string
	Value string
}

// Card is a titled block of rows shown on the dashboard.
type Card struct {
	Title string
	// Hero is a big display value (e.g. the current time or temperature).
	Hero string
	// Sub is small text rendered beside/under the hero.
	Sub string
	// Icon is a weather icon name ("" for none).
	Icon string
	// Forecast is an optional 3-day strip rendered under the rows.
	Forecast []ForecastDay
	// Table is an optional aligned table rendered before the rows.
	Table *Table
	Rows  []Row
}

// Table is an aligned table section: a header row of column labels above
// rows of label + right-aligned cells.
type Table struct {
	Header []string
	Rows   []TableRow
}

// TableRow is one table row. Cells[0] is the price, the rest align under
// the header columns. A row with no cells is a full-width section label.
type TableRow struct {
	Label string
	Cells []string
}

// ForecastDay is one column of the forecast strip.
type ForecastDay struct {
	Label string
	Icon  string
	Max   float64
	Min   float64
}

// envOr returns the environment variable's value, or def when unset.
func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// fetchOnce performs a single GET with the given timeout, returning the body
// and whether the failure is worth retrying (network errors, 429, 5xx).
func fetchOnce(rawurl string, timeout time.Duration) ([]byte, bool, error) {
	client := &http.Client{Timeout: timeout}
	req, err := http.NewRequest(http.MethodGet, rawurl, nil)
	if err != nil {
		return nil, false, err
	}
	// Some providers (Yahoo) reject requests without a user agent.
	req.Header.Set("User-Agent", "Mozilla/5.0 (X11; Linux x86_64) kindle-dashboard")
	resp, err := client.Do(req)
	if err != nil {
		return nil, true, err
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500:
		return nil, true, fmt.Errorf("http %d", resp.StatusCode)
	case resp.StatusCode != http.StatusOK:
		return nil, false, fmt.Errorf("http %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return nil, true, err
	}
	return body, false, nil
}

// fetchRetry GETs rawurl up to attempts times with exponential backoff
// (1s, 2s, ...) on retryable failures. Permanent failures (4xx) fail fast.
// A short stale-data delay is preferred over rendering wrong data.
func fetchRetry(rawurl string, attempts int, timeout time.Duration) ([]byte, error) {
	var lastErr error
	for i := 0; i < attempts; i++ {
		if i > 0 {
			delay := time.Duration(1<<uint(i-1)) * time.Second
			fmt.Printf("fetch %s failed (%v); retry %d/%d in %v\n", rawurl, lastErr, i, attempts-1, delay)
			time.Sleep(delay)
		}
		body, retryable, err := fetchOnce(rawurl, timeout)
		if err == nil {
			return body, nil
		}
		lastErr = err
		if !retryable {
			break
		}
	}
	return nil, fmt.Errorf("fetch failed after %d attempts: %w", attempts, lastErr)
}

// fetchGET is the default fetch: 3 attempts, 10s timeout each.
func fetchGET(rawurl string) ([]byte, error) {
	return fetchRetry(rawurl, 3, 10*time.Second)
}

// fetchQuote is the per-ticker fetch: 2 attempts, 6s timeout each, so a
// fully unreachable quotes provider cannot stall the whole render for long.
func fetchQuote(rawurl string) ([]byte, error) {
	return fetchRetry(rawurl, 2, 6*time.Second)
}

// currentTime returns the current time in the dashboard's display timezone
// (DASH_TZ, an IANA name), defaulting to America/Sao_Paulo.
func currentTime() time.Time {
	name := envOr("DASH_TZ", "America/Sao_Paulo")
	loc, err := time.LoadLocation(name)
	if err != nil {
		loc = time.UTC
	}
	return time.Now().In(loc)
}

// dashboardTitle returns the header title (DASH_TITLE, empty until named).
func dashboardTitle() string {
	return envOr("DASH_TITLE", "")
}

var weekdayShortPT = map[time.Weekday]string{
	time.Sunday: "Dom", time.Monday: "Seg", time.Tuesday: "Ter",
	time.Wednesday: "Qua", time.Thursday: "Qui", time.Friday: "Sex",
	time.Saturday: "Sáb",
}

// ---------- Weather (Open-Meteo, no API key) ----------

type openMeteoCurrent struct {
	Temperature float64 `json:"temperature_2m"`
	Apparent    float64 `json:"apparent_temperature"`
	Humidity    int     `json:"relative_humidity_2m"`
	WeatherCode int     `json:"weather_code"`
	WindSpeed   float64 `json:"wind_speed_10m"`
}

type openMeteoDaily struct {
	Time        []string  `json:"time"`
	WeatherCode []int     `json:"weather_code"`
	TempMax     []float64 `json:"temperature_2m_max"`
	TempMin     []float64 `json:"temperature_2m_min"`
}

type openMeteoResp struct {
	Current openMeteoCurrent `json:"current"`
	Daily   openMeteoDaily   `json:"daily"`
}

// wmoText maps WMO weather codes to short Portuguese descriptions.
func wmoText(code int) string {
	switch {
	case code == 0:
		return "Céu limpo"
	case code == 1:
		return "Predom. limpo"
	case code == 2:
		return "Parc. nublado"
	case code == 3:
		return "Nublado"
	case code == 45 || code == 48:
		return "Névoa"
	case code >= 51 && code <= 57:
		return "Garoa"
	case code >= 61 && code <= 67:
		return "Chuva"
	case code >= 71 && code <= 77:
		return "Neve"
	case code >= 80 && code <= 82:
		return "Pancadas"
	case code == 85 || code == 86:
		return "Nevasca"
	case code >= 95 && code <= 99:
		return "Tempestade"
	}
	return "—"
}

// wmoIcon maps WMO weather codes to icon names for the renderer.
func wmoIcon(code int) string {
	switch {
	case code == 0:
		return "clear"
	case code == 1, code == 2:
		return "partly"
	case code == 3:
		return "cloudy"
	case code == 45, code == 48:
		return "fog"
	case code >= 51 && code <= 57:
		return "drizzle"
	case code >= 61 && code <= 67:
		return "rain"
	case code >= 80 && code <= 82:
		return "showers"
	case code >= 71 && code <= 77, code == 85, code == 86:
		return "snow"
	case code >= 95 && code <= 99:
		return "storm"
	}
	return "cloudy"
}

func weatherCard() Card {
	city := envOr("DASH_CITY", "Blumenau")
	lat := envOr("DASH_LAT", "-26.9194")
	lon := envOr("DASH_LON", "-49.0661")
	tz := envOr("DASH_TZ", "America/Sao_Paulo")

	api := fmt.Sprintf("https://api.open-meteo.com/v1/forecast"+
		"?latitude=%s&longitude=%s"+
		"&current=temperature_2m,relative_humidity_2m,apparent_temperature,weather_code,wind_speed_10m"+
		"&daily=temperature_2m_max,temperature_2m_min,weather_code"+
		"&timezone=%s&forecast_days=3",
		url.QueryEscape(lat), url.QueryEscape(lon), url.QueryEscape(tz))

	title := "Tempo · " + city
	unavailable := Card{Title: title, Rows: []Row{{"", "Indisponível"}}}

	body, err := fetchGET(api)
	if err != nil {
		return unavailable
	}
	var w openMeteoResp
	if err := json.Unmarshal(body, &w); err != nil {
		return unavailable
	}

	rows := []Row{
		Row{"Umidade", fmt.Sprintf("%d%%", w.Current.Humidity)},
		Row{"Vento", fmt.Sprintf("%.0f km/h", w.Current.WindSpeed)},
	}

	// 3-day forecast strip (today, tomorrow, then the weekday name).
	var forecast []ForecastDay
	for i := 0; i < 3; i++ {
		if i >= len(w.Daily.Time) {
			break
		}
		f := ForecastDay{Icon: "cloudy"}
		switch i {
		case 0:
			f.Label = "Hoje"
		case 1:
			f.Label = "Amanhã"
		default:
			if d, err := time.Parse("2006-01-02", w.Daily.Time[i]); err == nil {
				f.Label = weekdayShortPT[d.Weekday()]
			}
		}
		if i < len(w.Daily.WeatherCode) {
			f.Icon = wmoIcon(w.Daily.WeatherCode[i])
		}
		if i < len(w.Daily.TempMax) {
			f.Max = w.Daily.TempMax[i]
		}
		if i < len(w.Daily.TempMin) {
			f.Min = w.Daily.TempMin[i]
		}
		forecast = append(forecast, f)
	}

	return Card{
		Title:    title,
		Icon:     wmoIcon(w.Current.WeatherCode),
		Hero:     fmt.Sprintf("%.0f°C", w.Current.Temperature),
		Sub:      fmt.Sprintf("%s · sensação %.0f°C", wmoText(w.Current.WeatherCode), w.Current.Apparent),
		Rows:     rows,
		Forecast: forecast,
	}
}

// ---------- Markets (Yahoo Finance, no API key) ----------

// indexQuotes are always shown, in this order, at the top of the card.
// Currencies (dólar/euro) live in the Câmbio card with their 1D/5D/1M trends.
var indexQuotes = []struct {
	symbol string
	label  string
	dec    int
	prefix string
}{
	{"^BVSP", "IBOV", 0, ""},
	{"^GSPC", "S&P 500", 0, "US$ "},
}

// defaultQuotes is the watchlist; the card shows its biggest movers.
var defaultQuotes = []struct {
	symbol string
	label  string
	dec    int
	prefix string
}{
	// Brazilian stocks.
	{"AGRO3.SA", "AGRO3", 2, "R$ "},
	{"BBAS3.SA", "BBAS3", 2, "R$ "},
	{"BBDC4.SA", "BBDC4", 2, "R$ "},
	{"BPAC11.SA", "BPAC11", 2, "R$ "},
	{"CSAN3.SA", "CSAN3", 2, "R$ "},
	{"EGIE3.SA", "EGIE3", 2, "R$ "},
	{"ITUB4.SA", "ITUB4", 2, "R$ "},
	{"KLBN11.SA", "KLBN11", 2, "R$ "},
	{"MDIA3.SA", "MDIA3", 2, "R$ "},
	{"RADL3.SA", "RADL3", 2, "R$ "},
	{"RDOR3.SA", "RDOR3", 2, "R$ "},
	{"VALE3.SA", "VALE3", 2, "R$ "},
	{"WEGE3.SA", "WEGE3", 2, "R$ "},
	// Equity ETF and fixed-income ETF.
	{"AUVP11.SA", "AUVP11", 2, "R$ "},
	{"AUPO11.SA", "AUPO11", 2, "R$ "},
	// Real-estate funds (logistics, malls) and real-estate credit fund.
	{"BTLG11.SA", "BTLG11", 2, "R$ "},
	{"XPML11.SA", "XPML11", 2, "R$ "},
	{"RECR11.SA", "RECR11", 2, "R$ "},
	// Dollar funds.
	{"QQQ", "QQQ", 2, "US$ "},
	{"AOK", "AOK", 2, "US$ "},
	{"SPHQ", "SPHQ", 2, "US$ "},
}

type yahooChart struct {
	Chart struct {
		Result []struct {
			Meta struct {
				RegularMarketPrice float64 `json:"regularMarketPrice"`
				ChartPreviousClose float64 `json:"chartPreviousClose"`
				PreviousClose      float64 `json:"previousClose"`
			} `json:"meta"`
			Indicators struct {
				Quote []struct {
					Close []float64 `json:"close"`
				} `json:"quote"`
			} `json:"indicators"`
		} `json:"result"`
		Error any `json:"error"`
	} `json:"chart"`
}

// ptNum formats a number with Brazilian grouping (1.234,56).
func ptNum(v float64, dec int) string {
	neg := v < 0
	s := strconv.FormatFloat(math.Abs(v), 'f', dec, 64)
	parts := strings.SplitN(s, ".", 2)
	intPart := parts[0]
	var b strings.Builder
	for i, r := range intPart {
		if i > 0 && (len(intPart)-i)%3 == 0 {
			b.WriteByte('.')
		}
		b.WriteRune(r)
	}
	if len(parts) == 2 {
		b.WriteByte(',')
		b.WriteString(parts[1])
	}
	if neg {
		return "-" + b.String()
	}
	return b.String()
}

// yahooCloses returns the daily closes for the last ~3 months of a symbol.
func yahooCloses(symbol string) ([]float64, error) {
	api := "https://query1.finance.yahoo.com/v8/finance/chart/" +
		url.QueryEscape(symbol) + "?range=3mo&interval=1d"
	body, err := fetchQuote(api)
	if err != nil {
		return nil, err
	}
	var c yahooChart
	if err := json.Unmarshal(body, &c); err != nil {
		return nil, err
	}
	if c.Chart.Error != nil || len(c.Chart.Result) == 0 ||
		len(c.Chart.Result[0].Indicators.Quote) == 0 {
		return nil, fmt.Errorf("no series for %s", symbol)
	}
	raw := c.Chart.Result[0].Indicators.Quote[0].Close
	closes := []float64{}
	for _, v := range raw {
		if v > 0 { // drop null slots (decoded as 0)
			closes = append(closes, v)
		}
	}
	if len(closes) < 2 {
		return nil, fmt.Errorf("not enough closes for %s", symbol)
	}
	return closes, nil
}

// pctChange returns the percentage change of the last close against the
// close `back` positions earlier.
func pctChange(closes []float64, back int) (float64, bool) {
	if len(closes) <= back {
		return 0, false
	}
	base := closes[len(closes)-1-back]
	if base == 0 {
		return 0, false
	}
	return (closes[len(closes)-1] - base) / base * 100, true
}

// chgTxt renders an arrow and percentage, e.g. "▲0,5%" (the arrow carries
// the direction, so no sign is needed and cells stay narrow).
func chgTxt(chg float64) string {
	arrow := "▲"
	if chg < 0 {
		arrow = "▼"
	}
	return fmt.Sprintf("%s%s%%", arrow, ptNum(math.Abs(chg), 1))
}

// trendCells returns the 1D/5D/1M percentage cells for daily closes.
func trendCells(closes []float64) []string {
	cells := []string{}
	for _, back := range []int{1, 5, 22} {
		if chg, ok := pctChange(closes, back); ok {
			cells = append(cells, chgTxt(chg))
		} else {
			cells = append(cells, "—")
		}
	}
	return cells
}

func marketsCard() Card {
	table := Table{Header: []string{"1D", "5D", "1M"}}

	// Indices first, always shown, with the full tendency.
	for _, q := range indexQuotes {
		closes, err := yahooCloses(q.symbol)
		if err != nil {
			table.Rows = append(table.Rows, TableRow{Label: q.label, Cells: []string{"—"}})
			continue
		}
		cells := []string{fmt.Sprintf("%s%s", q.prefix, ptNum(closes[len(closes)-1], q.dec))}
		cells = append(cells, trendCells(closes)...)
		table.Rows = append(table.Rows, TableRow{Label: q.label, Cells: cells})
		time.Sleep(150 * time.Millisecond)
	}

	// Watchlist: keep only the biggest movers (by 1D change), ranked.
	type mover struct {
		label  string
		closes []float64
		chg    float64
		dec    int
		prefix string
	}
	var movers []mover
	for _, q := range defaultQuotes {
		closes, err := yahooCloses(q.symbol)
		if err != nil {
			continue
		}
		chg, _ := pctChange(closes, 1)
		movers = append(movers, mover{q.label, closes, chg, q.dec, q.prefix})
		time.Sleep(150 * time.Millisecond)
	}
	sort.Slice(movers, func(i, j int) bool { return movers[i].chg > movers[j].chg })

	var gains, losses []mover
	for _, m := range movers {
		if m.chg > 0 && len(gains) < 3 {
			gains = append(gains, m)
		}
	}
	for i := len(movers) - 1; i >= 0; i-- {
		if movers[i].chg < 0 && len(losses) < 3 {
			losses = append(losses, movers[i])
		}
	}
	addMoverRows := func(section string, ms []mover) {
		if len(ms) == 0 {
			return
		}
		table.Rows = append(table.Rows, TableRow{Label: section})
		for _, m := range ms {
			cells := []string{fmt.Sprintf("%s%s", m.prefix, ptNum(m.closes[len(m.closes)-1], m.dec))}
			cells = append(cells, trendCells(m.closes)...)
			table.Rows = append(table.Rows, TableRow{Label: m.label, Cells: cells})
		}
	}
	addMoverRows("Altas", gains)
	addMoverRows("Baixas", losses)

	return Card{Title: "Mercados", Table: &table}
}

// ---------- Indicators (Banco Central SGS API, no key) ----------

type bcbSeries []struct {
	Data  string `json:"data"`
	Valor string `json:"valor"`
}

// bcbLatest returns the most recent value of an SGS series (last 6 months).
func bcbLatest(series int) (float64, error) {
	now := currentTime()
	from := now.AddDate(0, -6, 0).Format("02/01/2006")
	to := now.Format("02/01/2006")
	api := fmt.Sprintf("https://api.bcb.gov.br/dados/serie/bcdata.sgs.%d/dados?formato=json&dataInicial=%s&dataFinal=%s",
		series, url.QueryEscape(from), url.QueryEscape(to))
	body, err := fetchGET(api)
	if err != nil {
		return 0, err
	}
	var r bcbSeries
	if err := json.Unmarshal(body, &r); err != nil {
		return 0, err
	}
	if len(r) == 0 {
		return 0, fmt.Errorf("no data for series %d", series)
	}
	v := strings.ReplaceAll(r[len(r)-1].Valor, ",", ".")
	return strconv.ParseFloat(v, 64)
}

func indicatorsCard() Card {
	title := "Câmbio & Indicadores"
	table := Table{Header: []string{"1D", "5D", "1M"}}

	// Dólar and euro with the 1D/5D/1M tendency.
	for _, c := range []struct {
		symbol string
		label  string
	}{
		{"BRL=X", "Dólar"},
		{"EURBRL=X", "Euro"},
	} {
		closes, err := yahooCloses(c.symbol)
		if err != nil {
			table.Rows = append(table.Rows, TableRow{Label: c.label, Cells: []string{"—"}})
			continue
		}
		cells := []string{"R$ " + ptNum(closes[len(closes)-1], 2)}
		cells = append(cells, trendCells(closes)...)
		table.Rows = append(table.Rows, TableRow{Label: c.label, Cells: cells})
	}

	rows := []Row{}
	// 432 = Selic meta (% a.a.), 13522 = IPCA acumulado em 12 meses (%).
	if selic, err := bcbLatest(432); err == nil {
		rows = append(rows, Row{"Selic", fmt.Sprintf("%s%% a.a.", ptNum(selic, 2))})
	} else {
		rows = append(rows, Row{"Selic", "—"})
	}
	if ipca, err := bcbLatest(13522); err == nil {
		rows = append(rows, Row{"IPCA 12m", fmt.Sprintf("%s%%", ptNum(ipca, 2))})
	} else {
		rows = append(rows, Row{"IPCA 12m", "—"})
	}

	return Card{Title: title, Table: &table, Rows: rows}
}

// buildCards assembles every card, top to bottom, for the dashboard.
func buildCards() []Card {
	return []Card{
		weatherCard(),
		marketsCard(),
		indicatorsCard(),
	}
}
