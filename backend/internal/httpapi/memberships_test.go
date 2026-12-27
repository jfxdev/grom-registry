package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jfxdev/grom/backend/internal/constants"
	"github.com/jfxdev/grom/backend/internal/foundation"
	identityapp "github.com/jfxdev/grom/backend/internal/identity/application"
	identitystore "github.com/jfxdev/grom/backend/internal/identity/infrastructure/persistence/bun"
	"github.com/jfxdev/grom/backend/internal/platform/database"
	projectapp "github.com/jfxdev/grom/backend/internal/projects/application"
	projectstore "github.com/jfxdev/grom/backend/internal/projects/infrastructure/persistence/bun"
)

func TestListMembershipsReachesEveryMemberOfEachKind(t *testing.T) {
	ctx := context.Background()
	db, engine, err := database.Open(ctx, "sqlite://file:httpapi-memberships-test?mode=memory&cache=shared")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := database.Migrate(ctx, db, engine, time.Second, slog.Default()); err != nil {
		t.Fatal(err)
	}
	identity := identityapp.New(identitystore.New(db), time.Hour)
	if err := identity.BootstrapAdmin(ctx, "admin@example.com", "admin", "secret-password"); err != nil {
		t.Fatal(err)
	}
	_, admin, err := identity.Login(ctx, "admin@example.com", "secret-password")
	if err != nil {
		t.Fatal(err)
	}
	projects := projectapp.New(projectstore.New(db))
	server := &Server{identity: identity, projects: projects, logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	adminRef := principalForUser(admin)
	if _, err := projects.Create(ctx, adminRef, true, "docker", "docker", constants.ProjectModeStandard, ""); err != nil {
		t.Fatal(err)
	}
	addMember := func(kind string, id foundation.ID) {
		t.Helper()
		if err := projects.SetMembership(ctx, adminRef, true, "docker", foundation.PrincipalRef{Kind: kind, ID: id}, constants.RoleWriter); err != nil {
			t.Fatal(err)
		}
	}
	list := func(query url.Values) (int, membershipPageResponse) {
		t.Helper()
		response := httptest.NewRecorder()
		server.listMemberships(response, withUserAndParams(
			httptest.NewRequest(http.MethodGet, "http://grom/api/v1/projects/docker/members?"+query.Encode(), nil),
			admin, map[string]string{"project": "docker"},
		))
		var page membershipPageResponse
		if response.Code == http.StatusOK {
			if err := json.NewDecoder(response.Body).Decode(&page); err != nil {
				t.Fatal(err)
			}
		}
		return response.Code, page
	}

	for index := range 6 {
		account, err := identity.CreateServiceAccount(ctx, fmt.Sprintf("Robot %d", index), fmt.Sprintf("robot-%d", index), "")
		if err != nil {
			t.Fatal(err)
		}
		addMember(constants.PrincipalServiceAccount, account.ID)
	}
	// Six service accounts and the owner fit on one default page.
	if code, page := list(url.Values{}); code != http.StatusOK || len(page.Items) != 7 || page.Total != 7 || page.NextCursor != "" {
		t.Fatalf("default page = %d, %#v", code, page)
	}

	for index := range 6 {
		created, err := identity.CreateUser(ctx, fmt.Sprintf("robot-owner-%d@example.com", index), fmt.Sprintf("owner-%d", index))
		if err != nil {
			t.Fatal(err)
		}
		addMember(constants.PrincipalUser, created.User.ID)
	}
	for _, test := range []struct {
		kind, search string
		want         int
	}{
		{constants.PrincipalUser, "", 7},
		{constants.PrincipalServiceAccount, "", 6},
		{constants.PrincipalUser, "ROBOT", 6},
		{constants.PrincipalServiceAccount, "robot", 6},
		{"", "robot", 12},
		{constants.PrincipalUser, "nobody", 0},
	} {
		t.Run(test.kind+"/"+test.search, func(t *testing.T) {
			query := url.Values{"limit": {"5"}}
			if test.kind != "" {
				query.Set("kind", test.kind)
			}
			if test.search != "" {
				query.Set("q", test.search)
			}
			seen := map[foundation.ID]bool{}
			for {
				code, page := list(query)
				if code != http.StatusOK || page.Total != test.want {
					t.Fatalf("page = %d, %#v, want total %d", code, page, test.want)
				}
				for _, item := range page.Items {
					if seen[item.PrincipalID] || (test.kind != "" && item.PrincipalKind != test.kind) {
						t.Fatalf("unexpected member %#v", item)
					}
					seen[item.PrincipalID] = true
				}
				if page.NextCursor == "" {
					break
				}
				query.Set("cursor", page.NextCursor)
			}
			if len(seen) != test.want {
				t.Fatalf("reached %d members, want %d", len(seen), test.want)
			}
		})
	}

	longName := strings.Repeat("界", 200)
	for index := range 2 {
		account, err := identity.CreateServiceAccount(ctx, longName, fmt.Sprintf("long-%d", index), "")
		if err != nil {
			t.Fatal(err)
		}
		addMember(constants.PrincipalServiceAccount, account.ID)
	}
	longQuery := url.Values{"q": {longName}, "kind": {constants.PrincipalServiceAccount}, "limit": {"1"}}
	_, first := list(longQuery)
	longQuery.Set("cursor", first.NextCursor)
	if code, second := list(longQuery); code != http.StatusOK || len(second.Items) != 1 || first.NextCursor == "" {
		t.Fatalf("cursor of the longest search = %d, %#v", code, second)
	}

	_, users := list(url.Values{"kind": {constants.PrincipalUser}, "limit": {"5"}})
	if code, _ := list(url.Values{"kind": {constants.PrincipalServiceAccount}, "cursor": {users.NextCursor}}); code != http.StatusBadRequest {
		t.Fatalf("cursor of another kind: expected 400, got %d", code)
	}
	for _, kind := range []string{"", "robot"} {
		if code, _ := list(url.Values{"kind": {kind}}); code != http.StatusBadRequest {
			t.Fatalf("kind %q: expected 400, got %d", kind, code)
		}
	}
}
