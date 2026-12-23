// Copyright (C) 2026 Crychic Contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package matrix

import (
	"fmt"
	"html"
	"strings"

	"maunium.net/go/mautrix/id"

	"crychic/internal/matrix/mxlink"
	"crychic/internal/state"
)

func formatRoomMentionLink(alias string) string {
	href := id.RoomAlias(alias).URI().MatrixToURL()
	return `<a href="` + html.EscapeString(href) + `">` + html.EscapeString(alias) + `</a>`
}

// protectRoomMentionsForMarkdown replaces bare #alias:server tokens outside
// Markdown backtick code spans with placeholders so underscores/punctuation
// inside room aliases are never mangled by Markdown, expanding them into
// matrix.to HTML links.
func protectRoomMentionsForMarkdown(text string) (string, []emotePlaceholder) {
	if !strings.Contains(text, "#") || !strings.Contains(text, ":") {
		return text, nil
	}
	var b strings.Builder
	b.Grow(len(text) + 32)
	var reps []emotePlaceholder
	n := len(text)
	inCodeTicks := 0

	for i := 0; i < n; {
		if text[i] == '`' {
			j := i
			for j < n && text[j] == '`' {
				j++
			}
			count := j - i
			b.WriteString(text[i:j])
			if inCodeTicks == 0 {
				inCodeTicks = count
			} else if count == inCodeTicks {
				inCodeTicks = 0
			}
			i = j
			continue
		}
		if inCodeTicks == 0 && text[i] == '#' && (i == 0 || mxlink.IsBoundaryBefore(text[i-1])) {
			if seg, ok := mxlink.BareRefAt(text[i:]); ok {
				raw := seg.Text
				tok := fmt.Sprintf("CRYCHICROOM%dX", len(reps))
				for strings.Contains(text, tok) {
					tok += "Z"
				}
				reps = append(reps, emotePlaceholder{
					token:   tok,
					imgHTML: formatRoomMentionLink(raw),
				})
				b.WriteString(tok)
				i += len(raw)
				continue
			}
		}
		b.WriteByte(text[i])
		i++
	}
	if len(reps) == 0 {
		return text, nil
	}
	return b.String(), reps
}

func formatUserMentionLink(uid id.UserID, displayName string) string {
	label := strings.TrimSpace(displayName)
	if label == "" {
		label = string(uid)
	}
	href := uid.URI().MatrixToURL()
	return `<a href="` + html.EscapeString(href) + `">` + html.EscapeString(label) + `</a>`
}

const roomMentionToken = "@room"

// isRoomMentionAt reports whether s starts with a standalone @room token.
// A following ':' marks a user ID such as @room:server instead.
func isRoomMentionAt(s string) bool {
	if !strings.HasPrefix(s, roomMentionToken) {
		return false
	}
	if len(s) == len(roomMentionToken) {
		return true
	}
	switch s[len(roomMentionToken)] {
	case ' ', '\t', '\n', '\r', '.', ',', ';', '!', '?', ')', ']', '"', '\'':
		return true
	}
	return false
}

// protectUserMentionsForMarkdown replaces @user:server tokens outside Markdown
// backtick code spans with alphanumeric placeholders so underscores/punctuation
// inside Matrix user IDs are never mangled by Markdown, and returns the unique
// list of mentioned user IDs along with HTML link replacements. roomMention
// reports a standalone @room outside code spans, which stays plain text.
func protectUserMentionsForMarkdown(text string, members []state.Member) (out string, reps []emotePlaceholder, mentioned []id.UserID, roomMention bool) {
	if !strings.Contains(text, "@") {
		return text, nil, nil, false
	}
	memberNames := make(map[id.UserID]string, len(members))
	for _, m := range members {
		if m.UserID != "" {
			// Other clients label the pill themselves, so it carries the
			// name without the user ID that disambiguation adds.
			memberNames[m.UserID] = state.NameBesideUserID(m.DisplayName, m.UserID)
		}
	}

	var b strings.Builder
	b.Grow(len(text) + 32)
	seen := make(map[id.UserID]struct{})
	n := len(text)
	inCodeTicks := 0

	for i := 0; i < n; {
		if text[i] == '`' {
			j := i
			for j < n && text[j] == '`' {
				j++
			}
			count := j - i
			b.WriteString(text[i:j])
			if inCodeTicks == 0 {
				inCodeTicks = count
			} else if count == inCodeTicks {
				inCodeTicks = 0
			}
			i = j
			continue
		}
		if inCodeTicks == 0 && text[i] == '@' {
			// Require start-of-string or non-identifier boundary before '@' so
			// emails like foo@bar.com are not mistaken for Matrix user IDs.
			prevOK := i == 0 || text[i-1] == ' ' || text[i-1] == '\t' || text[i-1] == '\n' || text[i-1] == '\r' || text[i-1] == '(' || text[i-1] == '[' || text[i-1] == '"' || text[i-1] == '\''
			if prevOK && isRoomMentionAt(text[i:]) {
				roomMention = true
				b.WriteString(roomMentionToken)
				i += len(roomMentionToken)
				continue
			}
			if prevOK {
				if seg, ok := mxlink.BareRefAt(text[i:]); ok {
					uid := seg.User
					if _, dup := seen[uid]; !dup {
						seen[uid] = struct{}{}
						mentioned = append(mentioned, uid)
					}
					tok := fmt.Sprintf("CRYCHICMENTION%dX", len(reps))
					for strings.Contains(text, tok) {
						tok += "Z"
					}
					reps = append(reps, emotePlaceholder{
						token:   tok,
						imgHTML: formatUserMentionLink(uid, memberNames[uid]),
					})
					b.WriteString(tok)
					i += len(seg.Text)
					continue
				}
			}
		}
		b.WriteByte(text[i])
		i++
	}
	if len(reps) == 0 {
		return text, nil, nil, roomMention
	}
	return b.String(), reps, mentioned, roomMention
}
