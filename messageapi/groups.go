package messageapi

import (
	"net/http"
	"sort"
	"strings"
)

type groupResponse struct {
	JID  string `json:"jid"`
	Name string `json:"name"`
}

type groupsResponse struct {
	Groups []groupResponse `json:"groups"`
}

func (server *Server) listGroups(writer http.ResponseWriter, request *http.Request) {
	if server.groups == nil {
		writeError(
			writer,
			http.StatusServiceUnavailable,
			"groups_unavailable",
			"group listing is unavailable",
		)
		return
	}
	filter := strings.TrimSpace(request.URL.Query().Get("name"))
	groups, err := server.groups.GetJoinedGroups(request.Context())
	if err != nil {
		writeError(
			writer,
			http.StatusBadGateway,
			"groups_unavailable",
			"could not list WhatsApp groups",
		)
		return
	}
	response := groupsResponse{Groups: make([]groupResponse, 0, len(groups))}
	for _, group := range groups {
		if group == nil ||
			(filter != "" && !strings.EqualFold(strings.TrimSpace(group.Name), filter)) {
			continue
		}
		response.Groups = append(response.Groups, groupResponse{
			JID:  group.JID.String(),
			Name: group.Name,
		})
	}
	sort.Slice(response.Groups, func(left, right int) bool {
		return strings.ToLower(response.Groups[left].Name) <
			strings.ToLower(response.Groups[right].Name)
	})
	writeJSON(writer, http.StatusOK, response)
}
