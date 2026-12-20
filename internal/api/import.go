package api

import (
	"fmt"
	"net/http"

	"github.com/andrdru/reqpad/internal/curlimport"
)

type importCurlRequest struct {
	Curl  string            `json:"curl"`
	Roles map[string]string `json:"roles"`
}

type importCurlResponse struct {
	Fields []curlimport.Field `json:"fields"`
	YAML   string             `json:"yaml"`
}

func (*API) handleCurlImport(w http.ResponseWriter, r *http.Request) {
	var req importCurlRequest

	if err := decodeJSON(w, r, &req); err != nil {
		writeRequestError(w, err)

		return
	}

	parsed, err := curlimport.Parse(req.Curl)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())

		return
	}

	roles, err := parseRoles(req.Roles)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())

		return
	}

	fields := curlimport.Classify(parsed)
	for i := range fields {
		if role, ok := roles[fields[i].ID]; ok {
			fields[i].Role = role
		}
	}

	_, yaml, err := curlimport.ToScenario(parsed, roles)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())

		return
	}

	writeJSON(w, http.StatusOK, importCurlResponse{Fields: fields, YAML: yaml})
}

func parseRoles(raw map[string]string) (map[string]curlimport.Role, error) {
	roles := make(map[string]curlimport.Role, len(raw))

	for id, value := range raw {
		role := curlimport.Role(value)

		switch role {
		case curlimport.RoleHardcode, curlimport.RoleInput, curlimport.RoleRandom:
			roles[id] = role
		default:
			return nil, fmt.Errorf("api.parseRoles: %w: invalid role %q for field %q", ErrInvalidRequest, value, id)
		}
	}

	return roles, nil
}
