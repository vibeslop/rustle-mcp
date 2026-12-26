package youtube

import (
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/vibeslop/rustle-mcp/v2/internal/jsonv"
	"github.com/vibeslop/rustle-mcp/v2/internal/rustle"
)

var videoID = regexp.MustCompile(`^[A-Za-z0-9_-]{11}$`)

// Protobuf filters: search results of type video; a channel's Videos and Search tabs.
const (
	videosOnly   = "EgIQAQ=="
	channelsOnly = "EgIQAg=="
	videosTab    = "EgZ2aWRlb3PyBgQKAjoA"
	searchTab    = "EgZzZWFyY2jyBgQKAloA"
)

func text(value any) string { return rustle.Cut(TextOf(value), 300) }

var bareCount = regexp.MustCompile(`^[\d.,]+\s?[KMB]?$`)

// Views says what a count counts: YouTube shows "155K" beside a play icon.
func Views(value string) string {
	clean := strings.Join(strings.FieldsFunc(value, rustle.IsSpace), " ")
	if bareCount.MatchString(clean) {
		return clean + " views"
	}
	return clean
}

var (
	durationBadge = regexp.MustCompile(`^[0-9:]+$`)
	viewWords     = regexp.MustCompile(`\bviews?\b|\bwatching\b`)
	ageWords      = regexp.MustCompile(`\bago\b|^(streamed|premiered|scheduled)\b`)
)

// lockup maps the newer card layout of channel pages onto videoRenderer's fields.
func lockup(card *jsonv.Object) *jsonv.Object {
	metadata := jsonv.Obj(jsonv.Get(card, "metadata", "lockupMetadataViewModel"))
	video := &jsonv.Object{}
	set := func(key string, value any) {
		for i, k := range video.Keys {
			if k == key {
				video.Values[i] = value
				return
			}
		}
		video.Keys = append(video.Keys, key)
		video.Values = append(video.Values, value)
	}
	simple := func(s string) *jsonv.Object {
		return &jsonv.Object{Keys: []string{"simpleText"}, Values: []any{s}}
	}
	title := metadata.Get("title")
	if title == nil {
		title = &jsonv.Object{}
	}
	set("videoId", card.Get("contentId"))
	set("title", title)
	image := card.Get("contentImage")
	if image == nil {
		image = &jsonv.Object{}
	}
	jsonv.Walk(image, func(child *jsonv.Object) bool {
		badge := jsonv.Obj(child.Get("thumbnailBadgeViewModel"))
		if badge != nil && durationBadge.MatchString(jsonv.String(badge.Get("text"))) {
			set("lengthText", simple(jsonv.String(badge.Get("text"))))
			return false
		}
		return true
	})
	for index, row := range jsonv.Arr(jsonv.Get(metadata, "metadata", "contentMetadataViewModel", "metadataRows")) {
		for _, part := range jsonv.Arr(jsonv.Get(row, "metadataParts")) {
			value := text(jsonv.Get(part, "text"))
			if value == "" {
				continue
			}
			label := strings.ToLower(jsonv.String(jsonv.Get(part, "accessibilityLabel")))
			icon := jsonv.String(jsonv.Get(part, "leadingIcon", "name"))
			switch {
			case strings.Contains(icon, "PLAY") || viewWords.MatchString(label+" "+strings.ToLower(value)):
				set("shortViewCountText", simple(value))
			case ageWords.MatchString(strings.ToLower(value)):
				set("publishedTimeText", simple(value))
			case index == 0 && video.Get("ownerText") == nil:
				set("ownerText", simple(value))
			}
		}
	}
	return video
}

// Results is the videos in a search or browse response, in YouTube's order, without thumbnails.
func Results(data any, limit int) ([]rustle.VideoRow, error) {
	if jsonv.Obj(data) == nil || !jsonv.Truthy(jsonv.Get(data, "contents")) {
		return nil, rustle.Fail("YouTube did not return public video results.", "UPSTREAM_UNAVAILABLE",
			"Wait a minute and retry. Consent pages or rate limits can block free browsing from this connection.").Retry(0)
	}
	return rowsOf(data, limit, text(jsonv.Get(data, "metadata", "channelMetadataRenderer", "title"))), nil
}

// rowsOf is the videos in a response; pageChannel stands in for a row's missing channel.
func rowsOf(data any, limit int, pageChannel string) []rustle.VideoRow {
	rows := []rustle.VideoRow{}
	seen := map[string]bool{}
	jsonv.Walk(data, func(node *jsonv.Object) bool {
		video := jsonv.Obj(node.Get("videoRenderer"))
		if video == nil {
			video = jsonv.Obj(node.Get("gridVideoRenderer"))
		}
		if video == nil {
			card := jsonv.Obj(node.Get("lockupViewModel"))
			if card == nil || jsonv.String(card.Get("contentType")) != "LOCKUP_CONTENT_TYPE_VIDEO" {
				return true
			}
			video = lockup(card)
		}
		id, ok := video.Get("videoId").(string)
		if !ok || !videoID.MatchString(id) || seen[id] {
			return true
		}
		seen[id] = true
		row := rustle.VideoRow{Title: text(video.Get("title"))}
		owner := video.Get("ownerText")
		if owner == nil {
			owner = video.Get("shortBylineText")
		}
		row.Channel = text(owner)
		if row.Channel == "" {
			row.Channel = pageChannel
		}
		row.Duration = text(video.Get("lengthText"))
		count := video.Get("shortViewCountText")
		if count == nil {
			count = video.Get("viewCountText")
		}
		row.Views = Views(text(count))
		row.Published = text(video.Get("publishedTimeText"))
		row.URL = Origin + "/watch?v=" + id
		rows = append(rows, row)
		return len(rows) < limit
	})
	return rows
}

// maxPages bounds a listing at 100 videos: YouTube sends about 20 search results or 30
// uploads a page.
const maxPages = 8

// paged is the first limit videos of a search or browse, following YouTube's continuation
// tokens past the first page.
func paged(c *rustle.Call, endpoint string, body map[string]any, limit int) ([]rustle.VideoRow, error) {
	return rerouted(c, "", func(c *rustle.Call) ([]rustle.VideoRow, error) { return pages(c, endpoint, body, limit) })
}

func pages(c *rustle.Call, endpoint string, body map[string]any, limit int) ([]rustle.VideoRow, error) {
	data, _, err := innertube(c.Ctx, endpoint, body, innertubeOptions{client: "WEB"})
	if err != nil {
		return nil, err
	}
	rows, err := Results(data, limit)
	if err != nil {
		return nil, err
	}
	channel := text(jsonv.Get(data, "metadata", "channelMetadataRenderer", "title"))
	for page := 1; len(rows) < limit && page < maxPages; page++ {
		// The first token continues the list; a channel page has others for its other sections.
		token := ""
		jsonv.Walk(data, func(node *jsonv.Object) bool {
			token, _ = jsonv.Get(node, "continuationItemRenderer", "continuationEndpoint", "continuationCommand", "token").(string)
			return token == ""
		})
		if token == "" {
			break
		}
		// A later page that fails leaves the pages already read.
		if data, _, err = innertube(c.Ctx, endpoint, map[string]any{"continuation": token}, innertubeOptions{client: "WEB"}); err != nil {
			break
		}
		before := len(rows)
		for _, row := range rowsOf(data, limit, channel) {
			if len(rows) < limit && !slices.ContainsFunc(rows, func(r rustle.VideoRow) bool { return r.URL == row.URL }) {
				rows = append(rows, row)
			}
		}
		if len(rows) == before {
			break
		}
	}
	return rows, nil
}

// Search uses InnerTube search, which answers in ~0.37 s against ~0.48 s for the results
// page, in under a third of the bytes. The videos-only filter keeps channels and playlists
// out, but also stops YouTube loosening a long query: "Malewicz: why delight matters in UX
// (2024)" found no videos with it and 8 without. A short list is topped up from the
// unfiltered search.
func Search(c *rustle.Call, query string, limit int) ([]rustle.VideoRow, error) {
	rows, err := paged(c, "search", map[string]any{"query": query, "params": videosOnly}, limit)
	if err != nil || len(rows) >= limit {
		return rows, err
	}
	loose, _, err := innertube(c.Ctx, "search", map[string]any{"query": query}, innertubeOptions{client: "WEB"})
	if err != nil {
		return rows, nil
	}
	more, err := Results(loose, limit)
	if err != nil {
		return rows, nil
	}
	strict := len(rows)
	for _, row := range more {
		if len(rows) < limit && !slices.ContainsFunc(rows[:strict], func(r rustle.VideoRow) bool { return r.URL == row.URL }) {
			rows = append(rows, row)
		}
	}
	if added := len(rows) - strict; added > 0 && strict > 0 {
		closely := "the first matches"
		if strict > 1 {
			closely = fmt.Sprintf("the first %d match", strict)
		}
		c.Notes.Add(closely + " the query closely, the rest loosely")
	}
	return rows, nil
}

func notChannel() *rustle.Error {
	return rustle.Fail("Use a YouTube channel URL, channel ID or @handle.", "INVALID_ARGUMENTS",
		"Pass channel as a link (https://www.youtube.com/@name), a UC... channel ID or an @handle.")
}

var (
	httpPrefix   = regexp.MustCompile(`(?i)^https?://`)
	channelTab   = regexp.MustCompile(`/(videos|shorts|streams|featured|search|about)$`)
	channelID    = regexp.MustCompile(`^UC[A-Za-z0-9_-]{22}$`)
	channelKind  = regexp.MustCompile(`^(@|channel/|c/|user/)`)
	channelShape = regexp.MustCompile(`^(?:@[^/?#\s]+|(?:channel|c|user)/[A-Za-z0-9_.-]+)$`)
)

// ChannelPath reads "@name", "channel/UC...", "c/name" or "user/name" from any of the
// forms people paste.
func ChannelPath(channel string) (string, error) {
	path := channel
	if httpPrefix.MatchString(channel) {
		u, err := url.Parse(channel)
		if err != nil {
			return "", notChannel()
		}
		host := strings.ToLower(u.Hostname())
		port := u.Port()
		if (host != "youtube.com" && host != "www.youtube.com" && host != "m.youtube.com") || u.User != nil ||
			(port != "" && port != "80" && port != "443") {
			return "", notChannel()
		}
		path = u.EscapedPath()
		if decoded, err := url.PathUnescape(path); err == nil {
			path = decoded
		}
	}
	path = channelTab.ReplaceAllString(strings.Trim(rustle.TrimSpace(path), "/"), "")
	if channelID.MatchString(path) {
		path = "channel/" + path
	} else if !channelKind.MatchString(path) {
		path = "@" + path
	}
	if !channelShape.MatchString(path) {
		return "", notChannel()
	}
	return path, nil
}

var browseIDs sync.Map

func browseID(c *rustle.Call, path string) (string, error) {
	if id, ok := strings.CutPrefix(path, "channel/"); ok {
		return id, nil
	}
	if known, ok := browseIDs.Load(path); ok {
		return known.(string), nil
	}
	response, _, err := innertube(c.Ctx, "navigation/resolve_url", map[string]any{"url": Origin + "/" + path},
		innertubeOptions{client: "WEB", allow: []int{400, 404}})
	if err != nil {
		return "", err
	}
	id, _ := jsonv.Get(response, "endpoint", "browseEndpoint", "browseId").(string)
	if !strings.HasPrefix(id, "UC") {
		return "", rustle.Fail("YouTube has no channel at "+path+".", "SOURCE_NOT_FOUND",
			"Check the handle, or find the channel with find_videos(query=...).")
	}
	browseIDs.Store(path, id)
	return id, nil
}

// encodeURIComponent escapes as JavaScript's encodeURIComponent does.
func encodeURIComponent(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || strings.IndexByte("-_.!~*'()", c) >= 0 {
			b.WriteByte(c)
			continue
		}
		b.WriteString("%" + strings.ToUpper(string("0123456789abcdef"[c>>4])) + strings.ToUpper(string("0123456789abcdef"[c&15])))
	}
	return b.String()
}

// formEncode encodes a value as URLSearchParams does: spaces as +, and every byte escaped
// but letters, digits and *-._.
func formEncode(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == ' ':
			b.WriteByte('+')
		case c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || strings.IndexByte("*-._", c) >= 0:
			b.WriteByte(c)
		default:
			b.WriteString("%" + strings.ToUpper(string("0123456789abcdef"[c>>4])) + strings.ToUpper(string("0123456789abcdef"[c&15])))
		}
	}
	return b.String()
}

// ChannelVideos lists a channel's latest videos, or its search results when query is set.
// source is the listing's URL.
func ChannelVideos(c *rustle.Call, channel, query string, limit int) (source string, rows []rustle.VideoRow, err error) {
	path, err := ChannelPath(channel)
	if err != nil {
		return "", nil, err
	}
	searching := rustle.TrimSpace(query) != ""
	escaped := strings.ReplaceAll(strings.ReplaceAll(encodeURIComponent(path), "%2F", "/"), "%40", "@")
	source = Origin + "/" + escaped + "/videos"
	if searching {
		source = Origin + "/" + escaped + "/search?query=" + formEncode(query)
	}
	id, err := browseID(c, path)
	if err != nil {
		return "", nil, err
	}
	body := map[string]any{"browseId": id, "params": videosTab}
	if searching {
		body = map[string]any{"browseId": id, "params": searchTab, "query": query}
	}
	rows, err = paged(c, "browse", body, limit)
	return source, rows, err
}

// SameName is a hint naming other channels called what a handle names, for a listing with
// few or no videos: agents guess handles from a creator's name, and a guess can name
// someone else. "@Malewicz" is a channel of 11 subscribers and 3 old uploads, and agents
// searching it for a designer's videos found nothing; the designer is @MalewiczHype. ""
// when a channel ID was passed, nothing else shares the name, or the search fails.
func SameName(c *rustle.Call, channel string) string {
	path, err := ChannelPath(channel)
	if err != nil || strings.HasPrefix(path, "channel/") {
		return ""
	}
	id, err := browseID(c, path)
	if err != nil {
		return ""
	}
	name := path[strings.IndexAny(path, "@/")+1:]
	data, _, err := innertube(c.Ctx, "search", map[string]any{"query": name, "params": channelsOnly}, innertubeOptions{client: "WEB"})
	if err != nil {
		return ""
	}
	type found struct {
		handle, about string
		subscribers   float64
	}
	describe := func(card *jsonv.Object) found {
		f := found{handle: strings.TrimPrefix(jsonv.String(jsonv.Get(card, "navigationEndpoint", "browseEndpoint", "canonicalBaseUrl")), "/"), about: text(card.Get("title"))}
		// YouTube puts the handle where the subscriber count was, and the count where the video count was.
		for _, key := range []string{"videoCountText", "subscriberCountText"} {
			if count := text(card.Get(key)); strings.Contains(count, "subscriber") {
				f.about += ", " + count
				f.subscribers = subscribers(count)
				break
			}
		}
		return f
	}
	var this *found
	var others []found
	jsonv.Walk(data, func(node *jsonv.Object) bool {
		if card := jsonv.Obj(node.Get("channelRenderer")); card != nil {
			if f := describe(card); jsonv.String(card.Get("channelId")) == id {
				this = &f
			} else if f.handle != "" {
				others = append(others, f)
			}
		}
		return true
	})
	// Only a bigger channel is likely the one meant; a big channel with no match for a
	// query is just that.
	var named []string
	for _, f := range others {
		if len(named) < 2 && (this == nil || f.subscribers > this.subscribers) {
			named = append(named, f.handle+" ("+f.about+")")
		}
	}
	if len(named) == 0 {
		return ""
	}
	about := ""
	if this != nil {
		about = " (" + this.about + ")"
	}
	return path + about + " may not be the channel you meant. Bigger ones by that name: " + strings.Join(named, ", ") + "."
}

var subscriberCount = regexp.MustCompile(`([\d.,]+)\s*([KMB]?)`)

// subscribers reads "195K subscribers" as 195000; 0 when there is no number.
func subscribers(count string) float64 {
	m := subscriberCount.FindStringSubmatch(count)
	if m == nil {
		return 0
	}
	n := rustle.Number(strings.ReplaceAll(m[1], ",", ""))
	if !rustle.Finite(n) {
		return 0
	}
	return n * map[string]float64{"": 1, "K": 1e3, "M": 1e6, "B": 1e9}[m[2]]
}
