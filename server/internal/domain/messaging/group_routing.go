package messaging

import (
	"sort"
	"strings"
	"unicode"

	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

// MentionTarget is an active bot already restricted to the room's membership.
type MentionTarget struct {
	ID, Name string
}

func nameRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.IsMark(r) || r == '_' || r == '-'
}

// ParseRoomMentions returns distinct bot IDs in first-mention order. Only
// recognized room members are resolved; text in an email address is not a
// mention. Resolve names at the original post, then store the IDs, not names.
func ParseRoomMentions(input string, roomBots []MentionTarget) []string {
	type candidate struct {
		id   string
		name []rune
	}
	candidates := make([]candidate, 0, len(roomBots))
	for _, bot := range roomBots {
		name := strings.TrimSpace(bot.Name)
		if bot.ID != "" && name != "" && !strings.ContainsRune(name, '@') {
			candidates = append(candidates, candidate{bot.ID, []rune(name)})
		}
	}
	// Prefer the full name if a shorter member name is a prefix.
	sort.SliceStable(candidates, func(i, j int) bool { return len(candidates[i].name) > len(candidates[j].name) })
	text := []rune(input)
	seen := make(map[string]bool)
	var ids []string
	for i := 0; i < len(text); i++ {
		if text[i] != '@' || (i > 0 && nameRune(text[i-1])) {
			continue
		}
		var match string
		var length int
		for _, bot := range candidates {
			end := i + 1 + len(bot.name)
			if length > len(bot.name) {
				break
			}
			if end > len(text) || (end < len(text) && nameRune(text[end])) {
				continue
			}
			if !strings.EqualFold(string(text[i+1:end]), string(bot.name)) {
				continue
			}
			if length == len(bot.name) && match != bot.id {
				// Ambiguous legacy directories must not dispatch the wrong bot.
				match = ""
				continue
			}
			match, length = bot.id, len(bot.name)
		}
		if match != "" && !seen[match] {
			seen[match] = true
			ids = append(ids, match)
		}
		i += length
	}
	return ids
}

// RoomResponderIDs computes a routing decision without scheduling any run.
// Persisted mention IDs survive bot renames. Membership and active status
// are checked again at dispatch, so a removed bot is never silently replaced.
func RoomResponderIDs(room protocol.Room, message protocol.Message, activeRoomBotIDs, mentionedIDs []string) []string {
	if message.RoomID != room.ID || room.ID == "" || room.OwnerID == "" ||
		message.OwnerUserID != room.OwnerID || (message.AuthorKind != "user" && message.AuthorKind != "bot") ||
		(message.AuthorKind == "user" && message.AuthorID != room.OwnerID) {
		return nil
	}
	active := make(map[string]bool, len(activeRoomBotIDs))
	for _, id := range activeRoomBotIDs {
		if id != "" {
			active[id] = true
		}
	}
	if message.AuthorKind == "bot" && !active[message.AuthorID] {
		return nil
	}
	switch room.Kind {
	case "dm":
		if message.AuthorKind == "user" && active[room.LeadBotID] {
			return []string{room.LeadBotID}
		}
	case "group":
		if len(mentionedIDs) == 0 {
			if message.AuthorKind == "user" && active[room.LeadBotID] {
				return []string{room.LeadBotID}
			}
			return nil
		}
		seen := make(map[string]bool)
		var result []string
		for _, id := range mentionedIDs {
			if active[id] && id != message.AuthorID && !seen[id] {
				seen[id] = true
				result = append(result, id)
			}
		}
		return result
	}
	return nil
}
