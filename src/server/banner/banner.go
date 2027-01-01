package banner

import (
	"fmt"
	"net"
	"net/netip"
	"os"
	"os/user"
	"runtime"
	"strconv"
	"strings"
	"time"

	commonbanner "github.com/casapps/casai/src/common/banner"
	"github.com/casapps/casai/src/common/i18n"
)

// ServerBannerInfo contains the resolved values for one server startup banner.
type ServerBannerInfo struct {
	AppName       string
	Version       string
	Mode          string
	Debugging     bool
	User          string
	Group         string
	ListeningHost string
	ListeningPort int
	URLs          []string
	OperatorToken string
	StartedAt     time.Time
	Timezone      *time.Location
	Language      string
	OutputEmoji   bool
}

// PrintServerStartupBanner builds and writes one localized startup banner.
func PrintServerStartupBanner(info ServerBannerInfo) error {
	return commonbanner.Print(BuildServerStartupBanner(info), info.OutputEmoji)
}

// BuildServerStartupBanner resolves localized labels and presentation lines.
func BuildServerStartupBanner(info ServerBannerInfo) commonbanner.Banner {
	locale, err := i18n.Load(info.Language)
	if err != nil {
		locale, _ = i18n.Load("en")
	}
	if info.AppName == "" {
		info.AppName = "casai"
	}
	if info.Mode == "" {
		info.Mode = "production"
	}
	if info.Timezone == nil {
		info.Timezone = time.UTC
	}

	mode := info.Mode
	if info.Debugging {
		mode += " [debugging]"
	}
	modeIcon := "🔧"
	if info.Mode == "production" {
		modeIcon = "🔒"
	}
	lines := []commonbanner.Line{
		{Plain: fmt.Sprintf("%s: %s", info.AppName, info.Version), Fancy: fmt.Sprintf("🚀 %s: %s 📦", info.AppName, info.Version)},
		{Plain: fmt.Sprintf("%s: %s", locale.Text("cli.running_in_mode_label"), mode), Fancy: fmt.Sprintf("%s %s: %s", modeIcon, locale.Text("cli.running_in_mode_label"), mode)},
		{Plain: bannerLabel(locale, "cli.banner_running_as_label", strings.TrimSpace(info.User+" "+info.Group)), Fancy: fmt.Sprintf("👤 %s: %s", locale.Text("cli.banner_running_as_label"), strings.TrimSpace(info.User+" "+info.Group))},
	}
	if info.ListeningHost != "" && info.ListeningPort > 0 {
		host := info.ListeningHost
		if address, parseErr := netip.ParseAddr(strings.Trim(host, "[]")); parseErr == nil && address.Is6() {
			host = "[" + strings.Trim(host, "[]") + "]"
		}
		listening := fmt.Sprintf("%s:%d", host, info.ListeningPort)
		lines = append(lines, commonbanner.Line{Plain: bannerLabel(locale, "cli.banner_listening_label", listening), Fancy: fmt.Sprintf("📡 %s: %s", locale.Text("cli.banner_listening_label"), listening)})
	}
	for _, url := range info.URLs {
		if strings.TrimSpace(url) != "" {
			lines = append(lines, commonbanner.Line{Plain: url, Fancy: "🌐 " + url})
		}
	}
	if info.OperatorToken != "" {
		shownOnce := locale.Text("cli.banner_shown_once")
		token := fmt.Sprintf("%s: %s (%s)", locale.Text("cli.banner_admin_token_label"), info.OperatorToken, shownOnce)
		lines = append(lines, commonbanner.Line{Plain: token, Fancy: "🔑 " + token})
	}
	started := fmt.Sprintf("%s %s", locale.Text("cli.banner_started_label"), i18n.FormatTimeInZone(info.StartedAt, locale.Meta.Code, info.Timezone))
	lines = append(lines, commonbanner.Line{Plain: started, Fancy: "✅ " + started})
	microURL := ""
	if len(info.URLs) > 0 {
		microURL = strings.TrimSpace(info.URLs[0])
	}
	micro := info.AppName
	if microURL != "" {
		micro += " " + microURL
	}
	smallToken := ""
	if info.OperatorToken != "" {
		smallToken = info.OperatorToken
	}
	return commonbanner.Banner{Lines: lines, Micro: micro, SmallToken: smallToken}
}

func bannerLabel(locale i18n.Locale, key, value string) string {
	return fmt.Sprintf("%s: %s", locale.Text(key), value)
}

// ProcessIdentity returns the effective process identity used by the banner.
func ProcessIdentity() (string, string) {
	current, err := user.Current()
	if err != nil {
		if runtime.GOOS == "windows" {
			return os.Getenv("USERNAME"), ""
		}
		return strconv.Itoa(os.Getuid()), strconv.Itoa(os.Getgid())
	}
	name := current.Username
	if name == "" {
		name = current.Uid
	}
	group := ""
	if runtime.GOOS == "windows" {
		return name, group
	}
	if current.Gid != "" {
		if record, lookupErr := user.LookupGroupId(current.Gid); lookupErr == nil {
			group = record.Name
		} else {
			group = current.Gid
		}
	}
	return name, group
}

// PrimaryListenHost resolves a public address first and then a non-loopback
// interface address, without exposing wildcard bind addresses.
func PrimaryListenHost(publicIPv4, publicIPv6 string) string {
	if publicIPv6 != "" {
		return publicIPv6
	}
	if publicIPv4 != "" {
		return publicIPv4
	}
	addresses, err := net.InterfaceAddrs()
	if err != nil {
		return ""
	}
	for _, address := range addresses {
		prefix, parseErr := netip.ParsePrefix(address.String())
		if parseErr != nil {
			continue
		}
		ip := prefix.Addr().Unmap()
		if ip.IsValid() && !ip.IsLoopback() && !ip.IsUnspecified() && !ip.IsLinkLocalUnicast() {
			return ip.String()
		}
	}
	return ""
}
