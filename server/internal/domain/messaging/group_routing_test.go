package messaging_test

import (
	"slices"
	"testing"

	"github.com/ihsieh31/alca-bots/server/internal/domain/messaging"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

func TestGroupMentionParsing(t *testing.T) {
	active := []messaging.MentionTarget{{ID: "a", Name: "Research"}, {ID: "b", Name: "Research Lead"}, {ID: "c", Name: "助理"}}
	got := messaging.ParseRoomMentions("info@Research @research lead，@助理 @RESEARCH @Research12 @助理", active)
	if !slices.Equal(got, []string{"b", "c", "a"}) {
		t.Fatalf("%v", got)
	}
	if got := messaging.ParseRoomMentions("@research", append(active, messaging.MentionTarget{ID: "duplicate", Name: "RESEARCH"})); len(got) != 0 {
		t.Fatalf("ambiguous resolved: %v", got)
	}
}

func TestGroupOnlyDispatchesAuthorizedActiveRoomBots(t *testing.T) {
	room := protocol.Room{ID: "room", OwnerID: "owner", Kind: "group", LeadBotID: "lead"}
	user := protocol.Message{RoomID: room.ID, OwnerUserID: room.OwnerID, AuthorKind: "user", AuthorID: room.OwnerID}
	bot := protocol.Message{RoomID: room.ID, OwnerUserID: room.OwnerID, AuthorKind: "bot", AuthorID: "helper"}
	active := []string{"lead", "helper"}
	for _, tt := range []struct {
		name           string
		kind           string
		message        protocol.Message
		mentions, want []string
	}{
		{"group lead", "group", user, nil, []string{"lead"}},
		{"group explicit", "group", user, []string{"helper", "other", "helper", "lead"}, []string{"helper", "lead"}},
		{"group stale mention never reroutes", "group", user, []string{"removed"}, nil},
		{"bot requires mention", "group", bot, nil, nil},
		{"bot doesn't trigger self", "group", bot, []string{"helper", "lead"}, []string{"lead"}},
		{"dm never autocalls", "dm", bot, []string{"lead"}, nil},
		{"dm calls its bot", "dm", user, nil, []string{"lead"}},
		{"task explicit trigger only", "task", user, []string{"lead"}, nil},
		{"guest explicit trigger only", "guest", user, []string{"lead"}, nil},
		{"other owner", "group", protocol.Message{RoomID: room.ID, OwnerUserID: "other", AuthorKind: "user", AuthorID: "other"}, []string{"lead"}, nil},
		{"unknown author", "group", protocol.Message{RoomID: room.ID, OwnerUserID: room.OwnerID, AuthorKind: "bot", AuthorID: "former"}, []string{"lead"}, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := room
			r.Kind = tt.kind
			if got := messaging.RoomResponderIDs(r, tt.message, active, tt.mentions); !slices.Equal(got, tt.want) {
				t.Fatalf("got %v want %v", got, tt.want)
			}
		})
	}
}
