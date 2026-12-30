package httpserver

import (
	"github.com/gin-gonic/gin"
	"icloud-api/internal/secure"
	"icloud-api/internal/store"
)

const publicationAdminProjectsKey = "publication_admin_projects"

func adminProjectAliasMatchesPublication(item store.AdminPoolProjectAliasPublication, link store.PoolProjectAlias) bool {
	if item.Alias.AccountID != link.AccountID || item.Alias.Address != link.Address ||
		!secure.HashEqual(item.Alias.APIKeyHash, link.APIKeyHash) {
		return false
	}
	if item.UsedLeaseID != "" {
		if item.UsedLeaseMode == store.PoolClientModeShared {
			return link.Source == "shared"
		}
		return link.Source == "claimed"
	}
	return item.BindingRevision > 0 && link.Source == "shared"
}

func (s *Server) rememberAdminProjectPublication(c *gin.Context, clientID string, links []store.PoolProjectAlias) error {
	ids := make([]int64, 0, len(links))
	for _, link := range links {
		ids = append(ids, link.AliasID)
	}
	snapshot, err := s.store.ReadAdminPoolProjectPublication(c.Request.Context(), clientID, ids)
	if err != nil {
		return err
	}
	for _, link := range links {
		item, exists := snapshot.Aliases[link.AliasID]
		if !exists || !adminProjectAliasMatchesPublication(item, link) {
			return store.ErrPublicationDraining
		}
		s.rememberPublicationAlias(c, item.Alias)
	}
	projects := map[string]store.AdminPoolProjectPublication{}
	if value, exists := c.Get(publicationAdminProjectsKey); exists {
		projects = value.(map[string]store.AdminPoolProjectPublication)
	}
	projects[clientID] = snapshot
	c.Set(publicationAdminProjectsKey, projects)
	return nil
}

func (s *Server) adminProjectPublicationScopes(c *gin.Context) []string {
	var scopes []string
	if value, exists := c.Get(publicationAdminProjectsKey); exists {
		for id := range value.(map[string]store.AdminPoolProjectPublication) {
			scopes = append(scopes, "client:"+id)
		}
	}
	return scopes
}

func (s *Server) adminProjectPublicationAuthorized(c *gin.Context) bool {
	value, exists := c.Get(publicationAdminProjectsKey)
	if !exists {
		return true
	}
	for clientID, previous := range value.(map[string]store.AdminPoolProjectPublication) {
		ids := make([]int64, 0, len(previous.Aliases))
		for id := range previous.Aliases {
			ids = append(ids, id)
		}
		current, err := s.store.ReadAdminPoolProjectPublication(c.Request.Context(), clientID, ids)
		if err != nil || current.TokenDigest != previous.TokenDigest || current.ClientEnabled != previous.ClientEnabled || len(current.Aliases) != len(previous.Aliases) {
			return false
		}
		for id, before := range previous.Aliases {
			after, exists := current.Aliases[id]
			if !exists || after.BindingRevision != before.BindingRevision || after.UsedLeaseID != before.UsedLeaseID || after.UsedLeaseMode != before.UsedLeaseMode {
				return false
			}
		}
	}
	return true
}
