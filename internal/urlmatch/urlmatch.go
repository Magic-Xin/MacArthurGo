package urlmatch

import "regexp"

const (
	biliVideo = `(?:(?:m|www)\.)?bilibili\.com/(?:[a-z]{2}(?:-[A-Za-z]{2,4})?/)?video/(BV[a-zA-Z0-9]+|av[0-9]+)`
	biliLive  = `live\.bilibili\.com/(\d+)`
	biliShort = `(?:b23\.tv|bili2233\.cn)\\?/[\w-]+`
)

var (
	biliVideoPattern = regexp.MustCompile(`(?:^|[^a-zA-Z0-9_.-])` + biliVideo)
	biliLivePattern  = regexp.MustCompile(biliLive)
	biliShortPattern = regexp.MustCompile(biliShort)
	// A card destination must itself be a supported link. Ignore query
	// parameters, including any unrelated URLs embedded in them.
	biliCardPattern = regexp.MustCompile(`^(?:(?:https?:)?//)?(` + biliShort + `|` + biliVideo + `|` + biliLive + `)(?:[/?#]|$)`)
)

func BiliCardLink(value string) (string, bool) {
	return firstCapture(biliCardPattern, value)
}

func BiliShortLink(value string) string {
	return biliShortPattern.FindString(value)
}

func BiliVideoID(value string) (string, bool) {
	return firstCapture(biliVideoPattern, value)
}

func BiliLiveRoomID(value string) (string, bool) {
	return firstCapture(biliLivePattern, value)
}

func firstCapture(pattern *regexp.Regexp, value string) (string, bool) {
	match := pattern.FindStringSubmatch(value)
	if len(match) < 2 {
		return "", false
	}
	return match[1], true
}
