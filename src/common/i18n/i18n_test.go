package i18n

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"
)

func TestEmbeddedLocaleParity(t *testing.T) {
	t.Parallel()
	if err := Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestUnsupportedLanguageFallsBackToEnglish(t *testing.T) {
	t.Parallel()
	locale, err := Load("xx")
	if err != nil {
		t.Fatal(err)
	}
	if locale.Meta.Code != "en" {
		t.Fatalf("unsupported language loaded as %q, want en", locale.Meta.Code)
	}
}

func TestSecurityReportEmailMessagesAreLocalized(t *testing.T) {
	t.Parallel()
	keys := []string{
		"security.report.status.heading",
		"security.report.tracking_id",
		"security.report.status.label",
		"security.report.cve_id",
		"security.report.status.triaged",
	}
	for _, language := range Languages() {
		locale, err := Load(language.Code)
		if err != nil {
			t.Fatalf("load %s locale: %v", language.Code, err)
		}
		for _, key := range keys {
			if message := locale.Text(key); message == key || message == "" {
				t.Errorf("%s locale has no message for %q", language.Code, key)
			}
		}
	}
}

func TestFormatDurationUsesLargestTwoLocalizedUnits(t *testing.T) {
	for _, test := range []struct {
		name     string
		value    time.Duration
		language string
		want     string
	}{
		{name: "two units", value: 2*time.Hour + 5*time.Minute + 40*time.Second, language: "en", want: "2 hours 5 minutes"},
		{name: "single unit", value: 30 * time.Second, language: "en", want: "30 seconds"},
		{name: "subsecond minimum", value: 0, language: "en", want: "1 second"},
		{name: "localized plural", value: 2 * time.Hour, language: "fr", want: "2 heures"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := FormatDuration(test.value, test.language); got != test.want {
				t.Fatalf("FormatDuration(%s, %q) = %q, want %q", test.value, test.language, got, test.want)
			}
		})
	}
}

func TestLocaleFormattingAndTimezoneHelpers(t *testing.T) {
	languages := Languages()
	if len(languages) == 0 || !Supported(" EN ") || Supported("xx") {
		t.Fatalf("language registry lookup failed: %+v", languages)
	}
	languages[0].PluralCategories[0] = "changed"
	if Languages()[0].PluralCategories[0] == "changed" {
		t.Fatal("Languages() exposed mutable internal plural categories")
	}
	locale, err := Load("en")
	if err != nil {
		t.Fatal(err)
	}
	if got := locale.Text("missing.key"); got != "missing.key" {
		t.Fatalf("missing translation = %q", got)
	}
	if got := TranslateFormat(locale, "duration.second", map[string]string{"count": "7"}); got == "" {
		t.Fatal("formatted translation is empty")
	}
	if got := Pluralize("duration.second", 2, "en"); got == "" {
		t.Fatal("plural translation is empty")
	}
	if got := FormatNumber(1234.5, "en"); got == "" {
		t.Fatal("formatted number is empty")
	}
	if got := FormatPercentage(0.25, "en"); got == "" {
		t.Fatal("formatted percentage is empty")
	}
	if got := FormatCurrency(12.5, "en", "USD"); got == "" {
		t.Fatal("formatted currency is empty")
	}
	if got := FormatCurrency(12.5, "en", "BAD"); got == "" {
		t.Fatal("fallback currency is empty")
	}
	zone := time.FixedZone("test", 2*60*60)
	when := time.Date(2026, time.January, 2, 3, 4, 5, 0, time.UTC)
	if got := FormatTimeInZone(when, "en", zone); got != when.In(zone).Format(locale.Messages["format.datetime"]) {
		t.Fatalf("zoned time = %q", got)
	}
	request := httptest.NewRequest("GET", "/", nil).WithContext(WithTimeZone(context.Background(), zone))
	if got := FormatTime(request, when, "en"); got != FormatTimeInZone(when, "en", zone) {
		t.Fatalf("request timezone formatting = %q", got)
	}
}
