package desktop

import (
	"io"
	"net/http"
	"strings"
	"time"

	"sshtool/internal/core"
)

const videoURLPrefix = "/_meridian-video/"

type videoGrant struct {
	token, session, identity, path, version string
}

func (s *Service) videoURL(id, identity string, preview core.Preview) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Reuse a grant for a video already open in another preview window.
	for _, grant := range s.videos {
		if grant.session == id && grant.identity == identity && grant.path == preview.Path && grant.version == preview.Version {
			return videoURLPrefix + grant.token
		}
	}
	token := core.NewID()
	if len(s.videos) == 128 {
		copy(s.videos, s.videos[1:])
		s.videos = s.videos[:127]
	}
	s.videos = append(s.videos, videoGrant{token, id, identity, preview.Path, preview.Version})
	return videoURLPrefix + token
}

func (s *Service) VideoAssets(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token, video := strings.CutPrefix(r.URL.Path, videoURLPrefix)
		if !video {
			next.ServeHTTP(w, r)
			return
		}
		if s.closed.Load() || core.ValidateID(token) != nil || r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.NotFound(w, r)
			return
		}
		s.mu.Lock()
		var grant videoGrant
		for _, candidate := range s.videos {
			if candidate.token == token {
				grant = candidate
				break
			}
		}
		s.mu.Unlock()
		if grant.token == "" {
			http.NotFound(w, r)
			return
		}
		identity, err := s.ssh.Identity(grant.session)
		if err != nil || identity != grant.identity {
			http.NotFound(w, r)
			return
		}
		f, size, err := s.files.OpenVideo(grant.session, grant.path, grant.version)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer f.Close()
		identity, err = s.ssh.Identity(grant.session)
		if err != nil || identity != grant.identity {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "video/mp4")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		http.ServeContent(w, r, "preview.mp4", time.Time{}, io.NewSectionReader(f, 0, size))
	})
}
