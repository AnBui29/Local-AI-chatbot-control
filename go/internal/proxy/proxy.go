package proxy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type Proxy struct {
	Scheme   string
	Host     string
	Port     int
	Username string
	Password string
}

type Input struct {
	Raw      string
	Scheme   string
	Host     string
	Port     string
	Username string
	Password string
}

type CheckResult struct {
	IP          string
	CountryCode string
	CountryName string
	LatencyMS   int
	CheckedAt   time.Time
}

var domainPattern = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?(?:\.[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?)*$`)

func Normalize(in Input) (Proxy, error) {
	scheme := strings.ToLower(strings.TrimSpace(in.Scheme))
	if scheme == "" {
		scheme = "http"
	}
	host := strings.TrimSpace(in.Host)
	portText := strings.TrimSpace(in.Port)
	username := strings.TrimSpace(in.Username)
	password := in.Password
	raw := strings.TrimSpace(in.Raw)

	if raw == "" && (strings.Contains(host, "://") || strings.Contains(host, "@")) {
		raw, host = host, ""
	}
	if raw == "" && (strings.Contains(username, "://") || strings.Contains(username, "@")) {
		raw, username = username, ""
	}
	if raw != "" {
		parsed, err := parseLine(raw, scheme)
		if err != nil {
			return Proxy{}, err
		}
		scheme = parsed.Scheme
		if host == "" {
			host = parsed.Host
		}
		if portText == "" && parsed.Port > 0 {
			portText = strconv.Itoa(parsed.Port)
		}
		if username == "" {
			username = parsed.Username
		}
		if password == "" {
			password = parsed.Password
		}
	}
	if host != "" && portText == "" {
		if splitHost, splitPort, ok := splitHostPortLoose(host); ok {
			host, portText = splitHost, splitPort
		}
	}
	if host != "" && isNumeric(host) && portText != "" && !isNumeric(portText) {
		host, portText = portText, host
	}
	if scheme != "http" && scheme != "https" {
		return Proxy{}, fmt.Errorf("chỉ hỗ trợ proxy HTTP hoặc HTTPS")
	}
	host = strings.Trim(strings.TrimSpace(host), "[]")
	if host == "" {
		return Proxy{}, errors.New("thiếu host/IP của proxy")
	}
	if strings.ContainsAny(host, "/?#@ \t\r\n") {
		return Proxy{}, errors.New("host/IP của proxy không hợp lệ")
	}
	if err := validateHost(host); err != nil {
		return Proxy{}, err
	}
	port := 0
	if portText == "" {
		if scheme == "https" {
			port = 443
		} else {
			port = 8080
		}
	} else {
		value, err := strconv.Atoi(portText)
		if err != nil || value < 1 || value > 65535 {
			return Proxy{}, errors.New("cổng proxy phải nằm trong khoảng 1-65535")
		}
		port = value
	}
	return Proxy{
		Scheme:   scheme,
		Host:     host,
		Port:     port,
		Username: username,
		Password: password,
	}, nil
}

func (p Proxy) URL() *url.URL {
	out := &url.URL{
		Scheme: p.Scheme,
		Host:   net.JoinHostPort(p.Host, strconv.Itoa(p.Port)),
	}
	if p.Username != "" || p.Password != "" {
		out.User = url.UserPassword(p.Username, p.Password)
	}
	return out
}

func (p Proxy) String() string {
	return p.URL().String()
}

func (p Proxy) Redacted() string {
	host := net.JoinHostPort(p.Host, strconv.Itoa(p.Port))
	if p.Username != "" {
		return fmt.Sprintf("%s://%s:***@%s", p.Scheme, url.User(p.Username).String(), host)
	}
	return fmt.Sprintf("%s://%s", p.Scheme, host)
}

func (p Proxy) Env() map[string]string {
	raw := p.String()
	noProxy := "127.0.0.1,localhost,::1"
	return map[string]string{
		"HTTP_PROXY":  raw,
		"HTTPS_PROXY": raw,
		"NO_PROXY":    noProxy,
		"http_proxy":  raw,
		"https_proxy": raw,
		"no_proxy":    noProxy,
	}
}

func HTTPClient(p Proxy, timeout time.Duration) *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = http.ProxyURL(p.URL())
	return &http.Client{Timeout: timeout, Transport: transport}
}

func Check(ctx context.Context, p Proxy, timeout time.Duration) (CheckResult, error) {
	client := HTTPClient(p, timeout)
	started := time.Now()
	body, err := fetchJSON(ctx, client, "https://ipwho.is/?fields=ip,country,country_code,success,message")
	latency := int(time.Since(started).Milliseconds())
	if err == nil {
		var info struct {
			Success     bool   `json:"success"`
			Message     string `json:"message"`
			IP          string `json:"ip"`
			Country     string `json:"country"`
			CountryCode string `json:"country_code"`
		}
		if decodeErr := json.Unmarshal(body, &info); decodeErr == nil && info.Success && strings.TrimSpace(info.IP) != "" {
			return CheckResult{
				IP:          info.IP,
				CountryCode: strings.ToUpper(info.CountryCode),
				CountryName: info.Country,
				LatencyMS:   latency,
				CheckedAt:   time.Now().UTC(),
			}, nil
		}
	}
	started = time.Now()
	body, err = fetchJSON(ctx, client, "https://ipinfo.io/json")
	latency = int(time.Since(started).Milliseconds())
	if err != nil {
		return CheckResult{}, err
	}
	var info struct {
		IP      string `json:"ip"`
		Country string `json:"country"`
		City    string `json:"city"`
	}
	if decodeErr := json.Unmarshal(body, &info); decodeErr != nil {
		return CheckResult{}, errors.New("không đọc được kết quả kiểm tra proxy")
	}
	if strings.TrimSpace(info.IP) == "" {
		return CheckResult{}, errors.New("proxy không trả về IP thoát")
	}
	return CheckResult{
		IP:          info.IP,
		CountryCode: strings.ToUpper(info.Country),
		CountryName: strings.ToUpper(info.Country),
		LatencyMS:   latency,
		CheckedAt:   time.Now().UTC(),
	}, nil
}

func fetchJSON(ctx context.Context, client *http.Client, endpoint string) ([]byte, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Accept", "application/json")
	response, err := client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("không kết nối được qua proxy: %w", err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, fmt.Errorf("dịch vụ kiểm tra trả về HTTP %d", response.StatusCode)
	}
	return body, nil
}

func parseLine(raw, fallbackScheme string) (Proxy, error) {
	raw = strings.TrimSpace(raw)
	if strings.Contains(raw, "://") {
		parsed, err := url.Parse(raw)
		if err != nil {
			return Proxy{}, errors.New("link proxy không hợp lệ")
		}
		scheme := strings.ToLower(parsed.Scheme)
		if scheme != "http" && scheme != "https" {
			return Proxy{}, fmt.Errorf("chỉ hỗ trợ proxy HTTP hoặc HTTPS")
		}
		host := parsed.Hostname()
		port := 0
		if parsed.Port() != "" {
			value, err := strconv.Atoi(parsed.Port())
			if err != nil {
				return Proxy{}, errors.New("cổng proxy không hợp lệ")
			}
			port = value
		}
		username, password := "", ""
		if parsed.User != nil {
			username = parsed.User.Username()
			password, _ = parsed.User.Password()
		}
		return Proxy{Scheme: scheme, Host: host, Port: port, Username: username, Password: password}, nil
	}
	if at := strings.LastIndex(raw, "@"); at > 0 {
		credentials := raw[:at]
		hostPort := raw[at+1:]
		username, password := "", ""
		if before, after, found := strings.Cut(credentials, ":"); found {
			username, password = before, after
		} else {
			username = credentials
		}
		host, portText, ok := splitHostPortLoose(hostPort)
		if !ok {
			host = hostPort
		}
		port := 0
		if portText != "" {
			value, err := strconv.Atoi(portText)
			if err != nil {
				return Proxy{}, errors.New("cổng proxy không hợp lệ")
			}
			port = value
		}
		return Proxy{Scheme: fallbackScheme, Host: host, Port: port, Username: username, Password: password}, nil
	}
	parts := strings.Split(raw, ":")
	if strings.HasPrefix(raw, "[") {
		if end := strings.Index(raw, "]"); end > 0 {
			host := raw[1:end]
			chunks := strings.SplitN(strings.TrimPrefix(raw[end+1:], ":"), ":", 3)
			if len(chunks) > 0 && isNumeric(chunks[0]) {
				value := Proxy{Scheme: fallbackScheme, Host: host, Port: parsePort(chunks[0])}
				if len(chunks) > 1 {
					value.Username = chunks[1]
				}
				if len(chunks) > 2 {
					value.Password = chunks[2]
				}
				return value, nil
			}
		}
	}
	if len(parts) == 2 {
		return Proxy{Scheme: fallbackScheme, Host: parts[0], Port: parsePort(parts[1])}, nil
	}
	if len(parts) >= 4 && looksLikeHost(parts[0]) && isNumeric(parts[1]) {
		return Proxy{
			Scheme:   fallbackScheme,
			Host:     parts[0],
			Port:     parsePort(parts[1]),
			Username: parts[2],
			Password: strings.Join(parts[3:], ":"),
		}, nil
	}
	if len(parts) >= 4 && looksLikeHost(parts[2]) && isNumeric(parts[3]) {
		return Proxy{
			Scheme:   fallbackScheme,
			Host:     parts[2],
			Port:     parsePort(parts[3]),
			Username: parts[0],
			Password: parts[1],
		}, nil
	}
	if len(parts) == 3 && looksLikeHost(parts[0]) && isNumeric(parts[1]) {
		return Proxy{Scheme: fallbackScheme, Host: parts[0], Port: parsePort(parts[1]), Username: parts[2]}, nil
	}
	if len(parts) == 3 && looksLikeHost(parts[2]) {
		return Proxy{Scheme: fallbackScheme, Host: parts[2], Username: parts[0], Password: parts[1]}, nil
	}
	return Proxy{}, errors.New("không nhận dạng được định dạng proxy")
}

func splitHostPortLoose(value string) (string, string, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", "", false
	}
	if strings.HasPrefix(value, "[") {
		end := strings.Index(value, "]")
		if end < 0 {
			return value, "", false
		}
		host := value[1:end]
		rest := strings.TrimPrefix(value[end+1:], ":")
		if rest == "" {
			return host, "", false
		}
		return host, rest, true
	}
	index := strings.LastIndex(value, ":")
	if index < 0 || index == len(value)-1 {
		return value, "", false
	}
	host, port := value[:index], value[index+1:]
	if strings.Contains(host, ":") {
		return value, "", false
	}
	if !isNumeric(port) {
		return value, "", false
	}
	return host, port, true
}

func validateHost(host string) error {
	if ip := net.ParseIP(host); ip != nil {
		if ip.IsLoopback() || ip.IsUnspecified() || ip.IsLinkLocalUnicast() || ip.IsMulticast() {
			return errors.New("không chấp nhận proxy trỏ vào địa chỉ nội bộ")
		}
		if ip.IsPrivate() && strings.TrimSpace(os.Getenv("PROXY_ALLOW_PRIVATE")) != "1" {
			return errors.New("không chấp nhận proxy trỏ vào địa chỉ nội bộ")
		}
		return nil
	}
	if !domainPattern.MatchString(host) {
		return errors.New("host/IP của proxy không hợp lệ")
	}
	return nil
}

func looksLikeHost(value string) bool {
	value = strings.Trim(strings.TrimSpace(value), "[]")
	if value == "" {
		return false
	}
	if net.ParseIP(value) != nil {
		return true
	}
	return strings.Contains(value, ".")
}

func isNumeric(value string) bool {
	if value == "" {
		return false
	}
	for _, char := range value {
		if char < '0' || char > '9' {
			return false
		}
	}
	return true
}

func parsePort(value string) int {
	number, err := strconv.Atoi(strings.TrimSpace(value))
	if err != nil || number < 1 || number > 65535 {
		return 0
	}
	return number
}
