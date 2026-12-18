package messaging

import (
	"context"
	"database/sql"
	"errors"
)

// RequireGroupCreator checks the current human membership and creator scope.
func (g *Groups) RequireGroupCreator(ctx context.Context, owner, room string) error {
	var allowed int
	err := g.service.db.Read(ctx).QueryRowContext(ctx, `
 SELECT 1 FROM messaging_rooms r JOIN messaging_room_members m
 ON m.owner_user_id=r.owner_id AND m.room_id=r.id
 WHERE r.id=? AND r.owner_id=? AND r.kind='group' AND m.member_kind='user' AND m.member_id=r.owner_id`, room, owner).Scan(&allowed)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	return err
}
