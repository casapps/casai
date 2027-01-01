package i18n

import (
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"math"
	"net/http"
	"sort"
	"strings"
	"time"

	"golang.org/x/text/currency"
	"golang.org/x/text/feature/plural"
	"golang.org/x/text/language"
	"golang.org/x/text/message"
	"golang.org/x/text/number"
)

//go:embed locales/*.json
var localeFiles embed.FS

type Language struct {
	Code             string
	Name             string
	NativeName       string
	Direction        string
	PluralCategories []string
}

type Locale struct {
	Meta     localeMeta                   `json:"meta"`
	Messages map[string]string            `json:"messages"`
	Plurals  map[string]map[string]string `json:"plurals"`
}

type localeMeta struct {
	Code       string `json:"code"`
	Name       string `json:"name"`
	NativeName string `json:"native_name"`
	Direction  string `json:"direction"`
}

var languages = []Language{
	{Code: "en", Name: "English", NativeName: "English", Direction: "ltr", PluralCategories: []string{"one", "other"}},
	{Code: "es", Name: "Spanish", NativeName: "Español", Direction: "ltr", PluralCategories: []string{"one", "other"}},
	{Code: "fr", Name: "French", NativeName: "Français", Direction: "ltr", PluralCategories: []string{"one", "other"}},
	{Code: "ar", Name: "Arabic", NativeName: "العربية", Direction: "rtl", PluralCategories: []string{"zero", "one", "two", "few", "many", "other"}},
	{Code: "de", Name: "German", NativeName: "Deutsch", Direction: "ltr", PluralCategories: []string{"one", "other"}},
	{Code: "it", Name: "Italian", NativeName: "Italiano", Direction: "ltr", PluralCategories: []string{"one", "many", "other"}},
}

func Languages() []Language {
	result := make([]Language, len(languages))
	copy(result, languages)
	for index := range result {
		result[index].PluralCategories = append([]string(nil), result[index].PluralCategories...)
	}
	return result
}

func Supported(code string) bool {
	for _, language := range languages {
		if language.Code == strings.ToLower(strings.TrimSpace(code)) {
			return true
		}
	}
	return false
}

func Load(code string) (Locale, error) {
	if !Supported(code) {
		code = "en"
	}
	data, err := fs.ReadFile(localeFiles, "locales/"+strings.ToLower(code)+".json")
	if err != nil {
		return Locale{}, fmt.Errorf("read locale %q: %w", code, err)
	}
	var locale Locale
	if err := json.Unmarshal(data, &locale); err != nil {
		return Locale{}, fmt.Errorf("decode locale %q: %w", code, err)
	}
	return locale, nil
}

func (locale Locale) Text(key string) string {
	if message, ok := locale.Messages[key]; ok {
		return message
	}
	english, err := Load("en")
	if err == nil {
		if message, ok := english.Messages[key]; ok {
			return message
		}
	}
	return key
}

func TranslateFormat(locale Locale, key string, values map[string]string) string {
	return formatMessage(locale.Text(key), values)
}

func TranslatePlural(locale Locale, key string, count int) string {
	forms := locale.Plurals[key]
	if count == 0 {
		if value, ok := forms["zero"]; ok {
			return formatMessage(value, map[string]string{"count": fmt.Sprint(count)})
		}
	}
	tag, err := language.Parse(locale.Meta.Code)
	if err != nil {
		tag = language.English
	}
	form := plural.Cardinal.MatchPlural(tag, count, 0, 0, 0, 0)
	category := map[plural.Form]string{plural.Zero: "zero", plural.One: "one", plural.Two: "two", plural.Few: "few", plural.Many: "many", plural.Other: "other"}[form]
	if value, ok := forms[category]; ok {
		return formatMessage(value, map[string]string{"count": fmt.Sprint(count)})
	}
	if value, ok := forms["other"]; ok {
		return formatMessage(value, map[string]string{"count": fmt.Sprint(count)})
	}
	return locale.Text(key)
}

func Pluralize(key string, count int, code string) string {
	locale, err := Load(code)
	if err != nil {
		locale, _ = Load("en")
	}
	return TranslatePlural(locale, key, count)
}

func formatMessage(message string, values map[string]string) string {
	keys := make([]string, 0, len(values))
	for name := range values {
		keys = append(keys, name)
	}
	sort.Slice(keys, func(left, right int) bool { return len(keys[left]) > len(keys[right]) })
	for _, name := range keys {
		message = strings.ReplaceAll(message, "{"+name+"}", values[name])
	}
	return message
}

func FormatNumber(value float64, code string) string {
	tag, err := language.Parse(code)
	if err != nil {
		tag = language.English
	}
	return message.NewPrinter(tag).Sprintf("%v", number.Decimal(value))
}

func FormatDuration(value time.Duration, code string) string {
	seconds := int64(math.Ceil(value.Seconds()))
	if seconds < 1 {
		seconds = 1
	}
	units := []struct {
		key   string
		value int64
	}{
		{key: "day", value: seconds / 86400},
		{key: "hour", value: seconds % 86400 / 3600},
		{key: "minute", value: seconds % 3600 / 60},
		{key: "second", value: seconds % 60},
	}
	locale, err := Load(code)
	if err != nil {
		locale, _ = Load("en")
	}
	parts := make([]string, 0, 2)
	for _, unit := range units {
		if unit.value == 0 {
			continue
		}
		parts = append(parts, TranslatePlural(locale, "duration."+unit.key, int(unit.value)))
		if len(parts) == 2 {
			break
		}
	}
	if len(parts) == 0 {
		return TranslatePlural(locale, "duration.second", 1)
	}
	return strings.Join(parts, " ")
}

func FormatPercentage(value float64, code string) string {
	tag, err := language.Parse(code)
	if err != nil {
		tag = language.English
	}
	return message.NewPrinter(tag).Sprintf("%v", number.Percent(value))
}

func FormatCurrency(value float64, code, currencyCode string) string {
	tag, err := language.Parse(code)
	if err != nil {
		tag = language.English
	}
	unit, err := currency.ParseISO(strings.ToUpper(currencyCode))
	if err != nil {
		return FormatNumber(value, code) + " " + strings.ToUpper(currencyCode)
	}
	return message.NewPrinter(tag).Sprintf("%v", currency.Symbol(unit.Amount(value)))
}

func FormatTimeInZone(value time.Time, language string, zone *time.Location) string {
	locale, err := Load(language)
	if err != nil {
		locale, _ = Load("en")
	}
	if zone == nil {
		zone = time.UTC
	}
	layout := locale.Messages["format.datetime"]
	if layout == "" {
		layout = time.RFC3339
	}
	formatted := value.In(zone).Format(layout)
	if am := locale.Messages["format.am"]; am != "" {
		formatted = strings.ReplaceAll(formatted, "AM", am)
	}
	if pm := locale.Messages["format.pm"]; pm != "" {
		formatted = strings.ReplaceAll(formatted, "PM", pm)
	}
	if digits := locale.Messages["format.digits"]; len([]rune(digits)) == 10 {
		var result strings.Builder
		for _, digit := range formatted {
			if digit >= '0' && digit <= '9' {
				result.WriteRune([]rune(digits)[digit-'0'])
			} else {
				result.WriteRune(digit)
			}
		}
		formatted = result.String()
	}
	return formatted
}

// FormatDateInZone formats a date with the locale's date layout and digits.
func FormatDateInZone(value time.Time, language string, zone *time.Location) string {
	locale, err := Load(language)
	if err != nil {
		locale, _ = Load("en")
	}
	if zone == nil {
		zone = time.UTC
	}
	layout := locale.Messages["format.date"]
	if layout == "" {
		layout = time.DateOnly
	}
	formatted := value.In(zone).Format(layout)
	if digits := locale.Messages["format.digits"]; len([]rune(digits)) == 10 {
		var result strings.Builder
		for _, digit := range formatted {
			if digit >= '0' && digit <= '9' {
				result.WriteRune([]rune(digits)[digit-'0'])
			} else {
				result.WriteRune(digit)
			}
		}
		formatted = result.String()
	}
	return formatted
}

type timeZoneContextKey struct{}

func WithTimeZone(ctx context.Context, zone *time.Location) context.Context {
	if zone == nil {
		return ctx
	}
	return context.WithValue(ctx, timeZoneContextKey{}, zone)
}

func FormatTime(r *http.Request, value time.Time, code string) string {
	zone, _ := r.Context().Value(timeZoneContextKey{}).(*time.Location)
	if zone == nil {
		zone, _ = time.LoadLocation("America/New_York")
	}
	return FormatTimeInZone(value, code, zone)
}

// FormatDate formats a date in the timezone attached to the request context.
func FormatDate(r *http.Request, value time.Time, code string) string {
	zone, _ := r.Context().Value(timeZoneContextKey{}).(*time.Location)
	if zone == nil {
		zone, _ = time.LoadLocation("America/New_York")
	}
	return FormatDateInZone(value, code, zone)
}

func Validate() error {
	files, err := localeFiles.ReadDir("locales")
	if err != nil {
		return fmt.Errorf("list embedded locales: %w", err)
	}
	registered := make(map[string]bool, len(languages))
	for _, language := range languages {
		registered[language.Code+".json"] = true
	}
	for _, file := range files {
		if !strings.HasSuffix(file.Name(), ".json") {
			continue
		}
		if !registered[file.Name()] {
			return fmt.Errorf("embedded locale %q is missing from the language registry", file.Name())
		}
		delete(registered, file.Name())
	}
	if len(registered) > 0 {
		missing := make([]string, 0, len(registered))
		for file := range registered {
			missing = append(missing, file)
		}
		sort.Strings(missing)
		return fmt.Errorf("language registry has no embedded locale files: %s", strings.Join(missing, ", "))
	}
	english, err := Load("en")
	if err != nil {
		return err
	}
	keys := make([]string, 0, len(english.Messages))
	for key := range english.Messages {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, language := range languages {
		locale, err := Load(language.Code)
		if err != nil {
			return err
		}
		if locale.Meta.Code != language.Code || locale.Meta.Name != language.Name || locale.Meta.NativeName != language.NativeName || locale.Meta.Direction != language.Direction {
			return fmt.Errorf("locale %q metadata does not match the language registry", language.Code)
		}
		if len(locale.Messages) != len(keys) {
			return fmt.Errorf("locale %q has %d messages; expected %d", language.Code, len(locale.Messages), len(keys))
		}
		for _, key := range keys {
			message, ok := locale.Messages[key]
			if !ok {
				return fmt.Errorf("locale %q is missing message %q", language.Code, key)
			}
			if strings.TrimSpace(message) == "" {
				return fmt.Errorf("locale %q has an empty message %q", language.Code, key)
			}
			if !samePlaceholders(english.Messages[key], message) {
				return fmt.Errorf("locale %q has different placeholders in message %q", language.Code, key)
			}
		}
		for _, key := range []string{"format.date", "format.time", "format.datetime"} {
			if locale.Messages[key] == "" {
				return fmt.Errorf("locale %q is missing date/time layout %q", language.Code, key)
			}
		}
		for key, forms := range locale.Plurals {
			enForms, exists := english.Plurals[key]
			if !exists {
				return fmt.Errorf("locale %q has orphan plural message %q", language.Code, key)
			}
			if _, ok := forms["other"]; !ok {
				return fmt.Errorf("locale %q plural message %q has no other form", language.Code, key)
			}
			for _, category := range language.PluralCategories {
				if _, ok := forms[category]; !ok {
					return fmt.Errorf("locale %q plural message %q is missing category %q", language.Code, key, category)
				}
			}
			for category := range forms {
				if !contains(language.PluralCategories, category) && category != "zero" {
					return fmt.Errorf("locale %q plural message %q has unsupported category %q", language.Code, key, category)
				}
				if !samePluralPlaceholders(enForms["other"], forms[category]) {
					return fmt.Errorf("locale %q plural message %q category %q has different placeholders", language.Code, key, category)
				}
			}
		}
		for key := range english.Plurals {
			if _, ok := locale.Plurals[key]; !ok {
				return fmt.Errorf("locale %q is missing plural message %q", language.Code, key)
			}
		}
	}
	return nil
}

func samePluralPlaceholders(left, right string) bool {
	leftValues, rightValues := placeholderNames(left), placeholderNames(right)
	filter := func(values []string) []string {
		out := values[:0]
		for _, value := range values {
			if value != "count" {
				out = append(out, value)
			}
		}
		return out
	}
	leftValues, rightValues = filter(leftValues), filter(rightValues)
	sort.Strings(leftValues)
	sort.Strings(rightValues)
	if len(leftValues) != len(rightValues) {
		return false
	}
	for index := range leftValues {
		if leftValues[index] != rightValues[index] {
			return false
		}
	}
	return true
}

func contains(values []string, value string) bool {
	for _, item := range values {
		if item == value {
			return true
		}
	}
	return false
}

func samePlaceholders(left, right string) bool {
	first, second := placeholderNames(left), placeholderNames(right)
	if len(first) != len(second) {
		return false
	}
	for index := range first {
		if first[index] != second[index] {
			return false
		}
	}
	return true
}

func placeholderNames(value string) []string {
	found := make([]string, 0)
	for value != "" {
		start := strings.IndexByte(value, '{')
		if start < 0 {
			break
		}
		end := strings.IndexByte(value[start+1:], '}')
		if end < 0 {
			break
		}
		found = append(found, value[start+1:start+1+end])
		value = value[start+2+end:]
	}
	sort.Strings(found)
	return found
}
