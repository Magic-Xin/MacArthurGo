package essentials

import (
	"MacArthurGo/internal/bot"
	"bytes"
	"context"
	"crypto/md5"
	"crypto/sha256"
	"fmt"
	"io"
	"log"
	"net/http"
	urlpkg "net/url"
	"regexp"
	"strings"
	"time"
)

// HTTPClient is shared across plugins so connections are pooled and every
// request has a finite upper bound.
var HTTPClient = &http.Client{
	Transport: http.DefaultTransport.(*http.Transport).Clone(),
	Timeout:   60 * time.Second,
}

func CheckArgumentArray(command string, args []string) bool {
	if command == "" || args == nil {
		return false
	}

	for _, arg := range args {
		if arg == command {
			return true
		}
	}
	return false
}

func CheckArgumentMap(command string, argsMap map[string]string) (string, bool) {
	if command == "" || argsMap == nil {
		return "", false
	}

	for key, value := range argsMap {
		if value == command {
			return key, true
		}
	}
	return "", false
}

func SplitArgument(message []bot.Segment) (res []string) {
	for _, msg := range message {
		if msg.Type == "text" {
			res = append(res, strings.Fields(msg.Text)...)
		}
	}
	return res
}

func GetImageKey(imageURL string) string {
	canonicalURL := imageURL
	if parsed, err := urlpkg.Parse(imageURL); err == nil {
		if query, queryErr := urlpkg.ParseQuery(parsed.RawQuery); queryErr == nil {
			for key := range query {
				// rkey authorizes media downloads and may be shared by different images.
				if strings.EqualFold(key, "rkey") {
					query.Del(key)
				}
			}
			parsed.RawQuery = query.Encode()
			parsed.ForceQuery = false
			parsed.Fragment = ""
			canonicalURL = parsed.String()
		}
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(canonicalURL)))
}

func FetchImageData(ctx context.Context, imageURL string) (*bytes.Buffer, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, imageURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := HTTPClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func(Body io.ReadCloser) {
		err := Body.Close()
		if err != nil {
			log.Printf("Image fetch close error: %v", err)
		}
	}(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("image request returned %s", resp.Status)
	}

	var imageData bytes.Buffer
	const maxImageSize = 20 << 20
	_, err = io.Copy(&imageData, io.LimitReader(resp.Body, maxImageSize+1))
	if err != nil {
		return nil, err
	}
	if imageData.Len() > maxImageSize {
		return nil, fmt.Errorf("image exceeds %d MiB", maxImageSize>>20)
	}

	return &imageData, nil
}

func GetOriginUrl(parent context.Context, url string) *string {
	ctx, cancel := context.WithTimeout(parent, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		log.Printf("Url parser request error: %v", err)
		return nil
	}
	resp, err := HTTPClient.Do(req)
	if err != nil {
		log.Printf("Url parser response error: %v", err)
		return nil
	}
	defer resp.Body.Close()

	originURL := resp.Request.URL.String()
	return &originURL
}

func Md5(origin []byte) string {
	return fmt.Sprintf("%x", md5.Sum(origin))
}

func RemoveMarkdown(input string) string {
	replacements := [][2]string{
		{`(?m)^#{1,6}\s*`, ""},           // Headers
		{`!\[([^\]]*)\]\([^)]+\)`, "$1"}, // Images, before links
		{`\[([^\]]+)\]\([^)]+\)`, "$1"},  // Links
		{`\*\*([^*]+)\*\*`, "$1"},        // Bold, before italic
		{`\*([^*]+)\*`, "$1"},            // Italic
		{"`([^`]+)`", "$1"},              // Inline code
		{`~~([^~]+)~~`, "$1"},            // Strikethrough
		{`(?m)^>\s*`, ""},                // Blockquotes
		{`(?m)^(\s*[-*+]\s+)`, ""},       // Unordered lists
		{`(?m)^\d+\.\s+`, ""},            // Ordered lists
		{`(?m)^(\s*[-*_]{3,}\s*)$`, ""},  // Horizontal rules
	}

	for _, replacement := range replacements {
		re := regexp.MustCompile(replacement[0])
		input = re.ReplaceAllString(input, replacement[1])
	}

	return input
}
