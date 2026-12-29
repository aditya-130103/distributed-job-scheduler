package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type accessScope struct {
	TeamID, ApplicationID, UserID, KeyID string
	Write                                bool
}

func resolveScope(r *http.Request, write bool, application string) (accessScope, error) {
	p, err := requestPrincipal(r)
	if err != nil {
		return accessScope{}, err
	}
	s := accessScope{TeamID: p.TeamID, ApplicationID: p.ApplicationID, UserID: p.UserID, KeyID: p.KeyID, Write: write}
	team := r.URL.Query().Get("team_id")
	filter := r.URL.Query().Get("application_id")
	if application != "" && filter != "" && application != filter {
		return s, fail(400, "application selections disagree")
	}
	if application != "" {
		filter = application
	}
	for _, id := range []string{team, filter} {
		if id != "" {
			if _, err := uuid.Parse(id); err != nil {
				return s, fail(400, "invalid scope identifier")
			}
		}
	}
	if p.UserID == "" {
		if (team != "" && team != s.TeamID) || (filter != "" && filter != s.ApplicationID) {
			return s, fail(404, "scope not found")
		}
		return s, nil
	}
	if team == "" {
		return s, fail(400, "team_id is required")
	}
	s.TeamID, s.ApplicationID = team, filter
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	var role string
	err = db.QueryRow(ctx, `SELECT m.role FROM team_memberships m JOIN teams t ON t.id=m.team_id JOIN users u ON u.id=m.user_id
  WHERE m.team_id=$1 AND m.user_id=$2 AND t.enabled AND u.enabled`, team, p.UserID).Scan(&role)
	if errors.Is(err, pgx.ErrNoRows) {
		return s, fail(404, "scope not found")
	}
	if err != nil {
		return s, err
	}
	if filter != "" {
		var exists bool
		if err = db.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM applications WHERE id=$1 AND team_id=$2)", filter, team).Scan(&exists); err != nil {
			return s, err
		}
		if !exists {
			return s, fail(404, "scope not found")
		}
	}
	if write && role != "operator" && role != "owner" {
		return s, fail(403, "operator role required")
	}
	return s, nil
}

// All parameters are bound. The alias and parameter offset are code constants.
// Recheck membership/capability inside each data operation, including conflicts.
func scopeSQL(alias string, start int) string {
	return fmt.Sprintf(`%s.team_id=$%d::uuid AND ($%d::text='' OR %s.application_id=NULLIF($%d,'')::uuid)
 AND ($%d::text='' OR EXISTS(SELECT 1 FROM team_memberships m JOIN teams t ON t.id=m.team_id JOIN users u ON u.id=m.user_id
 WHERE m.team_id=%s.team_id AND m.user_id::text=$%d AND t.enabled AND u.enabled AND (NOT $%d::boolean OR m.role IN ('operator','owner'))))`,
		alias, start, start+1, alias, start+1, start+2, alias, start+2, start+3)
}
func (s accessScope) args() []any { return []any{s.TeamID, s.ApplicationID, s.UserID, s.Write} }
