package httpapi

import (
	"io"
	"net/http"
	"regexp"

	"github.com/ploeg-hq/ploeg/pkg/changeproof"
	"github.com/ploeg-hq/ploeg/pkg/provider"
)

var commitName = regexp.MustCompile(`^[0-9a-f]{7,64}$`)

// maxProofFileBytes is the largest film or picture Ploeg hands on. A film of
// 100 seconds is a tenth of it.
const maxProofFileBytes = 100 << 20

func (s *Server) registerChangeProof(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/operator/work-items/{id}/change-proof/{commit}/{file}", s.handleChangeProofFile)
}

// handleChangeProofFile hands on one film or picture of a change proof from the
// forge's CI job (ADR-0217). Only files the job's report named can be asked for,
// and only by the names the facts give them, so no request reaches another
// artifact. Ploeg keeps no copy.
func (s *Server) handleChangeProofFile(w http.ResponseWriter, r *http.Request) {
	id, ok := operatorID(w, r)
	if !ok {
		return
	}
	commit, name := r.PathValue("commit"), r.PathValue("file")
	if !commitName.MatchString(commit) {
		operatorError(w, 400, "invalid_request", "Name the commit of the change proof in full.")
		return
	}
	principal, _ := OperatorPrincipalFromContext(r.Context())
	proof, err := s.Store.WorkItemChangeProof(r.Context(), id, principal.Teams, commit)
	if err != nil {
		s.operatorReadError(w, err)
		return
	}
	path := proof.Proof.File(name)
	mediaType := changeproof.MediaType(path)
	if path == "" || mediaType == "" {
		operatorError(w, 404, "not_found", "The change proof has no such file.")
		return
	}
	runner, can := s.Forges[proof.Forge].(provider.ProofJobRunner)
	if !can {
		operatorError(w, 503, "forge_unavailable", "Ploeg has no provider for the pull request's forge.")
		return
	}
	file, err := runner.ProofFile(r.Context(), proof.Repo, proof.JobID, path)
	if err != nil {
		s.Log.Warn("change proof file not read from the forge", "work_item", id, "repo", proof.Repo, "job", proof.JobID, "file", name, "err", err)
		operatorError(w, 502, "forge_unavailable", "The forge did not give the file. It may have cleaned up the CI job's files.")
		return
	}
	defer file.Close() //nolint:errcheck
	w.Header().Set("Content-Type", mediaType)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	w.Header().Set("Cache-Control", "private, max-age=3600")
	if _, err := io.Copy(w, io.LimitReader(file, maxProofFileBytes)); err != nil {
		s.Log.Debug("change proof file cut short", "work_item", id, "file", name, "err", err)
	}
}
