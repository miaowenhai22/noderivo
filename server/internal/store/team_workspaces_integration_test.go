package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/miaonex/noderivo/server/internal/database"
)

func TestDeleteUnusedDefaultWorkspace(t *testing.T) {
	ctx := context.Background()
	pool := newIntegrationDatabase(t)
	if err := database.Migrate(ctx, pool, "admin", "hash"); err != nil {
		t.Fatal(err)
	}
	s := NewPostgres(pool)
	admin, _, err := s.AuthenticateUser(ctx, "admin")
	if err != nil {
		t.Fatal(err)
	}
	user, err := s.CreateUser(ctx, "new-owner", "", "hash")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.CreateSession(ctx, "empty-session", "csrf", user.ID, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err = s.DeleteUnusedWorkspace(ctx, admin.ID, user.WorkspaceID); err != nil {
		t.Fatal(err)
	}
	session, err := s.GetSession(ctx, "empty-session")
	if err != nil || session.User.WorkspaceID != "" || session.User.ID != user.ID {
		t.Fatalf("zero-space session: %v %v", session.User, err)
	}
	var records int
	err = s.pool.QueryRow(WithWorkspace(ctx, ""), `SELECT count(*) FROM workspace_governance_events WHERE deleted_workspace_id=$1 AND deleted_by=$2 AND deleted_at IS NOT NULL`, user.WorkspaceID, admin.ID).Scan(&records)
	if err != nil || records != 1 {
		t.Fatal("missing deletion evidence", records, err)
	}
}

func TestTeamWorkspaceLifecycle(t *testing.T) {
	ctx := context.Background()
	pool := newIntegrationDatabase(t)
	if err := database.Migrate(ctx, pool, "admin", "test-hash"); err != nil {
		t.Fatal(err)
	}
	s := NewPostgres(pool)
	admin, _, err := s.AuthenticateUser(ctx, "admin")
	if err != nil {
		t.Fatal(err)
	}
	owner, err := s.CreateUser(ctx, "owner", "", "test-hash")
	if err != nil {
		t.Fatal(err)
	}
	member, err := s.CreateUser(ctx, "colleague", "", "test-hash")
	if err != nil {
		t.Fatal(err)
	}
	request := uuid.NewString()
	team, err := s.CreateWorkspace(ctx, admin.ID, owner.ID, "Team", request)
	if err != nil {
		t.Fatal(err)
	}
	replay, err := s.CreateWorkspace(ctx, admin.ID, owner.ID, "Team", request)
	if err != nil || team != replay {
		t.Fatal("creation replay", err)
	}
	if _, err = s.CreateWorkspace(ctx, admin.ID, owner.ID, "Other", request); !errors.Is(err, ErrWorkspaceConflict) {
		t.Fatal("request reuse", err)
	}
	if _, err = s.CreateWorkspace(ctx, owner.ID, owner.ID, "Other", uuid.NewString()); !errors.Is(err, ErrNotFound) {
		t.Fatal("regular creator", err)
	}
	unusedRequest := uuid.NewString()
	unused, err := s.CreateWorkspace(ctx, admin.ID, owner.ID, "Empty", unusedRequest)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.DeleteUnusedWorkspace(ctx, owner.ID, unused); !errors.Is(err, ErrNotFound) {
		t.Fatal("owner deleted workspace", err)
	}
	if err = s.DeleteUnusedWorkspace(ctx, admin.ID, unused); err != nil {
		t.Fatal("delete unused", err)
	}
	if _, err = s.CreateWorkspace(ctx, admin.ID, owner.ID, "Empty", unusedRequest); !errors.Is(err, ErrWorkspaceConflict) {
		t.Fatal("replayed deleted workspace", err)
	}
	if err = s.DeleteUnusedWorkspace(ctx, admin.ID, admin.WorkspaceID); !errors.Is(err, ErrWorkspaceConflict) {
		t.Fatal("deleted legacy workspace", err)
	}
	used, err := s.CreateWorkspace(ctx, admin.ID, owner.ID, "Once used", uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.pool.Exec(WithWorkspace(ctx, used), `INSERT INTO workspace_memberships(workspace_id,user_id) VALUES($1,$2)`, used, member.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = s.pool.Exec(WithWorkspace(ctx, used), `DELETE FROM workspace_memberships WHERE workspace_id=$1`, used); err != nil {
		t.Fatal(err)
	}
	if err = s.DeleteUnusedWorkspace(ctx, admin.ID, used); !errors.Is(err, ErrWorkspaceConflict) {
		t.Fatal("deleted previously used workspace", err)
	}
	if err = database.Migrate(ctx, pool, "admin", "unused"); err != nil {
		t.Fatal("restart", err)
	}
	users, err := s.ListUsers(ctx)
	if err != nil || len(users) != 3 {
		t.Fatal("duplicate users", err)
	}
	spaces, err := s.ListAccessibleWorkspaces(ctx, admin.ID)
	if err != nil || len(spaces) != 1 {
		t.Fatal("implicit admin access", spaces, err)
	}
	for _, login := range []string{"first", "second"} {
		if err = s.CreateSession(ctx, login, "csrf", owner.ID, time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	if err = s.SetSessionWorkspace(ctx, "first", owner.ID, team); err != nil {
		t.Fatal(err)
	}
	for login, want := range map[string]string{"first": team, "second": owner.WorkspaceID} {
		session, err := s.GetSession(ctx, login)
		if err != nil || session.User.WorkspaceID != want {
			t.Fatal("session scope", session, err)
		}
	}
	if _, err = s.CreateCLIToken(ctx, "local", "token", owner.ID, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	token, err := s.AuthenticateCLIToken(ctx, "token")
	if err != nil || token.User.WorkspaceID != team {
		t.Fatal("CLI default", err)
	}
	if _, err = s.SetUserStatus(ctx, owner.ID, "disabled"); !errors.Is(err, ErrWorkspaceConflict) {
		t.Fatal("owner disable", err)
	}
	if _, err = s.AddWorkspaceMember(ctx, team, owner.ID, member.Username); err != nil {
		t.Fatal(err)
	}
	if _, err = s.ChangeWorkspaceOwner(ctx, team, member.ID, "accept", "", "", ""); !errors.Is(err, ErrWorkspaceConflict) {
		t.Fatal("unsolicited accept", err)
	}
	if _, err = s.ChangeWorkspaceOwner(ctx, team, owner.ID, "offer", member.ID, "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err = s.ChangeWorkspaceOwner(ctx, team, member.ID, "accept", "", "", ""); err != nil {
		t.Fatal(err)
	}
	first, err := s.GetSession(ctx, "first")
	if err != nil || first.User.WorkspaceRole != "member" {
		t.Fatal("old owner role", err)
	}
	if _, err = s.FreezeWorkspaceOwner(ctx, admin.ID, member.ID, "local test"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.ChangeWorkspaceOwner(ctx, team, admin.ID, "recover", owner.ID, "local test", member.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = s.SetUserStatus(ctx, member.ID, "active"); err != nil {
		t.Fatal(err)
	}
	spaces, err = s.ListAccessibleWorkspaces(ctx, member.ID)
	if err != nil || len(spaces) != 1 || spaces[0].ID != member.WorkspaceID {
		t.Fatal("recovery access", spaces, err)
	}
	var count int
	if err = pool.QueryRow(ctx, `SELECT count(*) FROM workspace_governance_events WHERE workspace_id=$1`, team).Scan(&count); err != nil || count != 5 {
		t.Fatal("audit events", count, err)
	}
}

func TestInitialWorkspaceHandoverAndNoMembership(t *testing.T) {
	ctx := context.Background()
	pool := newIntegrationDatabase(t)
	if err := database.Migrate(ctx, pool, "admin", "hash"); err != nil {
		t.Fatal(err)
	}
	s := NewPostgres(pool)
	admin, _, err := s.AuthenticateUser(ctx, "admin")
	if err != nil {
		t.Fatal(err)
	}
	next, err := s.CreateUser(ctx, "successor", "", "hash")
	if err != nil {
		t.Fatal(err)
	}
	id := admin.WorkspaceID
	if _, err = s.AddWorkspaceMember(ctx, id, admin.ID, next.Username); err != nil {
		t.Fatal(err)
	}
	if _, err = s.ChangeWorkspaceOwner(ctx, id, admin.ID, "offer", next.ID, "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err = s.ChangeWorkspaceOwner(ctx, id, next.ID, "accept", "", "", ""); err != nil {
		t.Fatal(err)
	}
	if err = s.CreateSession(ctx, "tab", "csrf", admin.ID, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	sess, err := s.GetSession(ctx, "tab")
	if err != nil || sess.User.WorkspaceID != id || sess.User.WorkspaceRole != "member" {
		t.Fatal("retained membership", sess, err)
	}
	if err = s.RemoveWorkspaceMember(ctx, id, next.ID, admin.ID); err != nil {
		t.Fatal(err)
	}
	if err = database.Migrate(ctx, pool, "admin", "hash"); err != nil {
		t.Fatal(err)
	}
	user, _, err := s.AuthenticateUser(ctx, "admin")
	if err != nil || user.WorkspaceID != "" {
		t.Fatal("account without a workspace", user, err)
	}
	sess, err = s.GetSession(ctx, "tab")
	if err != nil || sess.User.WorkspaceID != "" || sess.User.WorkspaceRole != "" {
		t.Fatal("revoked session scope", sess, err)
	}
	spaces, err := s.ListAccessibleWorkspaces(ctx, next.ID)
	if err != nil || len(spaces) != 2 {
		t.Fatal("owned workspaces", spaces, err)
	}
}
