package messageapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"whatsappBot/config"
	"whatsappBot/messageapi"

	"go.mau.fi/whatsmeow/types"
)

type fakeGroupLister struct {
	groups []*types.GroupInfo
}

func (lister fakeGroupLister) GetJoinedGroups(
	context.Context,
) ([]*types.GroupInfo, error) {
	return lister.groups, nil
}

func TestGroupListingFiltersByExactName(t *testing.T) {
	now := func() time.Time {
		return time.Date(2026, 11, 30, 16, 0, 0, 0, time.UTC)
	}
	_, store := newFixture(t, now)
	server := messageapi.New(
		config.Config{
			APIAddr:        "127.0.0.1:0",
			APIToken:       apiToken,
			APITargetGroup: targetGroup,
		},
		store,
		now,
		messageapi.WithGroupLister(fakeGroupLister{groups: []*types.GroupInfo{
			{
				JID:       types.NewJID("120363000000000001", types.GroupServer),
				GroupName: types.GroupName{Name: "Fitness accountability"},
			},
			{
				JID:       types.NewJID("120363000000000002", types.GroupServer),
				GroupName: types.GroupName{Name: "Other group"},
			},
		}}),
	)

	response := authenticatedRequest(
		t,
		server.Handler(),
		http.MethodGet,
		"/v1/groups?name=fitness%20ACCOUNTABILITY",
		nil,
		nil,
	)
	if response.Code != http.StatusOK {
		t.Fatalf("group response = %d %s", response.Code, response.Body.String())
	}
	var body struct {
		Groups []struct {
			JID  string `json:"jid"`
			Name string `json:"name"`
		} `json:"groups"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Groups) != 1 ||
		body.Groups[0].JID != "120363000000000001@g.us" ||
		body.Groups[0].Name != "Fitness accountability" {
		t.Fatalf("groups = %#v", body.Groups)
	}
}
