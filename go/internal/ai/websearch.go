package ai

// Best-effort web search for the web_search plugin, ported from
// shared/features/websearch.py. DuckDuckGo needs no key; Tavily needs the
// operator's API key (threaded through GenerateReplyWithSecrets). All network
// failures are swallowed and reported as no results, so a search outage never
// breaks the reply flow.

import (
	"context"
	"encoding/json"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"botcontrolplane/internal/features"
)

const webSearchUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 " +
	"(KHTML, like Gecko) Chrome/120 Safari/537.36"

// webSearchTimeout bounds a single search so a slow provider cannot stall the
// reply path. The 8s ceiling mirrors the Python default.
const webSearchTimeout = 8 * time.Second

var (
	ddgTitleRE   = regexp.MustCompile(`(?s)<a[^>]*class="result__a"[^>]*href="([^"]+)"[^>]*>(.*?)</a>`)
	ddgSnippetRE = regexp.MustCompile(`(?s)class="result__snippet"[^>]*>(.*?)</a>`)
	tagStripRE   = regexp.MustCompile(`<[^>]+>`)
)

// searchWeb runs one search and returns normalized hits, or nil on any error.
func (b *Brain) searchWeb(ctx context.Context, query, provider, apiKey string, maxResults int) []features.SearchResult {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil
	}
	if maxResults < 1 {
		maxResults = 1
	}
	client := http.DefaultClient
	if b.Gateway != nil && b.Gateway.HTTP != nil {
		client = b.Gateway.HTTP
	}
	searchCtx, cancel := context.WithTimeout(ctx, webSearchTimeout)
	defer cancel()
	if provider == "tavily" && apiKey != "" {
		return tavilySearch(searchCtx, client, query, apiKey, maxResults)
	}
	return duckDuckGoSearch(searchCtx, client, query, maxResults)
}

func stripTags(value string) string {
	return tagStripRE.ReplaceAllString(value, "")
}

func unwrapDDG(raw string) string {
	value := raw
	if strings.HasPrefix(value, "//") {
		value = "https:" + value
	}
	if strings.Contains(value, "duckduckgo.com/l/") && strings.Contains(value, "uddg=") {
		if parsed, err := url.Parse(value); err == nil {
			if target := parsed.Query().Get("uddg"); target != "" {
				return target
			}
		}
	}
	return value
}

func duckDuckGoSearch(ctx context.Context, client *http.Client, query string, maxResults int) []features.SearchResult {
	form := url.Values{"q": {query}}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://html.duckduckgo.com/html/", strings.NewReader(form.Encode()))
	if err != nil {
		return nil
	}
	request.Header.Set("User-Agent", webSearchUserAgent)
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response, err := client.Do(request)
	if err != nil {
		return nil
	}
	defer response.Body.Close()
	if response.StatusCode >= 400 {
		return nil
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, 4<<20))
	if err != nil {
		return nil
	}
	titles := ddgTitleRE.FindAllStringSubmatch(string(body), -1)
	snippets := ddgSnippetRE.FindAllStringSubmatch(string(body), -1)
	results := make([]features.SearchResult, 0, maxResults)
	for index, title := range titles {
		if index >= maxResults {
			break
		}
		snippet := ""
		if index < len(snippets) {
			snippet = stripTags(snippets[index][1])
		}
		results = append(results, features.SearchResult{
			Title:   truncateText(html.UnescapeString(stripTags(title[2])), 160),
			URL:     unwrapDDG(html.UnescapeString(title[1])),
			Snippet: truncateText(html.UnescapeString(snippet), 400),
		})
	}
	return results
}

func tavilySearch(ctx context.Context, client *http.Client, query, apiKey string, maxResults int) []features.SearchResult {
	payload, err := json.Marshal(map[string]any{
		"api_key":      apiKey,
		"query":        query,
		"max_results":  maxResults,
		"search_depth": "basic",
	})
	if err != nil {
		return nil
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.tavily.com/search", strings.NewReader(string(payload)))
	if err != nil {
		return nil
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := client.Do(request)
	if err != nil {
		return nil
	}
	defer response.Body.Close()
	if response.StatusCode >= 400 {
		return nil
	}
	var decoded struct {
		Results []struct {
			Title   string `json:"title"`
			URL     string `json:"url"`
			Content string `json:"content"`
		} `json:"results"`
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 4<<20)).Decode(&decoded); err != nil {
		return nil
	}
	results := make([]features.SearchResult, 0, maxResults)
	for index, item := range decoded.Results {
		if index >= maxResults {
			break
		}
		results = append(results, features.SearchResult{
			Title:   truncateText(item.Title, 160),
			URL:     item.URL,
			Snippet: truncateText(item.Content, 400),
		})
	}
	return results
}

func truncateText(value string, limit int) string {
	runes := []rune(value)
	if len(runes) <= limit {
		return value
	}
	return string(runes[:limit])
}
