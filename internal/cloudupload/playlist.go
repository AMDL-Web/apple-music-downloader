package cloudupload

import (
	"cmp"
	"context"
	"fmt"
	"time"
)

func (s *Service) appendPlaylist(ctx context.Context, j *JobDetail) error {
	token, err := s.token(ctx, j.AccountID)
	if err != nil {
		return err
	}
	cat := s.deps.Catalog
	seen := map[string]bool{}
	if j.ResolvedPlaylistID == "" {
		p, err := cat.CreatePlaylist(ctx, token, j.Options.CreatePlaylistName, "")
		if err != nil {
			return err
		}
		if p.ID == "" {
			return fmt.Errorf("Apple returned an empty playlist ID")
		}
		j.ResolvedPlaylistID, j.UpdatedAt = p.ID, time.Now().UTC()
		if err := s.deps.Store.SetCloudJob(context.WithoutCancel(ctx), j.JobSummary); err != nil {
			return err
		}
	} else {
		ids, err := cat.AllPlaylistTracks(ctx, token, j.ResolvedPlaylistID)
		if err != nil {
			return err
		}
		for _, id := range ids {
			seen[id] = true
		}
	}
	var add []string
	for _, i := range j.Items {
		if i.Status != ItemCompleted || i.PlaylistAppended {
			continue
		}
		id := cmp.Or(i.TargetCatalogID, i.UniversalID)
		if id == "" {
			return fmt.Errorf("missing playlist track ID at position %d", i.Position)
		}
		if seen[id] || seen[i.UniversalID] {
			continue
		}
		seen[id] = true
		add = append(add, id)
	}
	if len(add) > 0 {
		token, err = s.token(ctx, j.AccountID)
		if err != nil {
			return err
		}
		if err := cat.AddPlaylistTracks(ctx, token, j.ResolvedPlaylistID, add); err != nil {
			return err
		}
	}
	return s.deps.Store.MarkCloudPlaylistAppended(context.WithoutCancel(ctx), j.ID)
}
