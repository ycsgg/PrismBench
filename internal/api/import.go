package api

import (
	"archive/zip"
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/prismbench/prismbench/internal/domain"
	"github.com/prismbench/prismbench/internal/store"
)

const (
	maxJobImportUploadBytes    int64 = 2 << 30 // 2 GiB compressed ZIP upload
	maxJobImportExtractedBytes int64 = 8 << 30 // 8 GiB total extracted trace/meta bytes
	maxJobImportMetaFileBytes  int64 = 64 << 20
	maxJobImportZipEntries     int   = 50000
)

var validImportIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

type importJobSummary struct {
	OriginalJobID        string `json:"original_job_id"`
	ImportedJobID        string `json:"imported_job_id"`
	RemappedIDs          bool   `json:"remapped_ids"`
	IsAggregate          bool   `json:"is_aggregate"`
	ReplacedExisting     bool   `json:"replaced_existing"`
	TrialsImported       int    `json:"trials_imported"`
	TraceFilesImported   int    `json:"trace_files_imported"`
	ObservationsImported int    `json:"observations_imported"`
	ComparisonsImported  int    `json:"comparisons_imported"`
	DeliverablesImported int    `json:"deliverables_imported"`
}

type importJobResponse struct {
	Job     *domain.Job      `json:"job"`
	Trials  []domain.Trial   `json:"trials"`
	Summary importJobSummary `json:"summary"`
}

// handleImportJob handles POST /api/v1/jobs/import.
// Accepts multipart/form-data with:
//   - file: prismbench.export.v1 .zip archive (single-job or aggregated export)
//   - on_conflict (optional): rename (default) | replace | reject
//   - name (optional): display name override for the imported job
func (s *Server) handleImportJob(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	r.Body = http.MaxBytesReader(w, r.Body, maxJobImportUploadBytes+(8<<20))
	mr, err := r.MultipartReader()
	if err != nil {
		writeError(w, http.StatusBadRequest, "expected multipart/form-data upload: "+err.Error())
		return
	}

	onConflict := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("on_conflict")))
	nameOverride := strings.TrimSpace(r.URL.Query().Get("name"))

	var tmpPath string
	var uploadFilename string
	defer func() {
		if tmpPath != "" {
			_ = os.Remove(tmpPath)
		}
	}()

	for {
		part, nextErr := mr.NextPart()
		if errors.Is(nextErr, io.EOF) {
			break
		}
		if nextErr != nil {
			var maxErr *http.MaxBytesError
			if errors.As(nextErr, &maxErr) {
				writeError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("upload exceeds %d GiB limit", maxJobImportUploadBytes>>30))
				return
			}
			writeError(w, http.StatusBadRequest, "read multipart stream: "+nextErr.Error())
			return
		}

		formName := part.FormName()
		switch formName {
		case "on_conflict":
			raw, _ := io.ReadAll(io.LimitReader(part, 1024))
			_ = part.Close()
			if v := strings.ToLower(strings.TrimSpace(string(raw))); v != "" {
				onConflict = v
			}
		case "name":
			raw, _ := io.ReadAll(io.LimitReader(part, 4096))
			_ = part.Close()
			if v := strings.TrimSpace(string(raw)); v != "" {
				nameOverride = v
			}
		case "file":
			if tmpPath != "" {
				_ = part.Close()
				continue
			}
			uploadFilename = filepath.Base(strings.TrimSpace(part.FileName()))
			tmpFile, err := os.CreateTemp("", "prismbench-import-*.zip")
			if err != nil {
				_ = part.Close()
				writeError(w, http.StatusInternalServerError, "create temp archive file: "+err.Error())
				return
			}
			tmpPath = tmpFile.Name()
			n, copyErr := io.Copy(tmpFile, io.LimitReader(part, maxJobImportUploadBytes+1))
			closeFileErr := tmpFile.Close()
			_ = part.Close()
			if copyErr != nil {
				var maxErr *http.MaxBytesError
				if errors.As(copyErr, &maxErr) {
					writeError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("upload exceeds %d GiB limit", maxJobImportUploadBytes>>30))
					return
				}
				writeError(w, http.StatusBadRequest, "read uploaded file: "+copyErr.Error())
				return
			}
			if closeFileErr != nil {
				writeError(w, http.StatusInternalServerError, "flush temp archive file: "+closeFileErr.Error())
				return
			}
			if n == 0 {
				writeError(w, http.StatusBadRequest, "uploaded file is empty")
				return
			}
			if n > maxJobImportUploadBytes {
				writeError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("upload exceeds %d GiB limit", maxJobImportUploadBytes>>30))
				return
			}
		default:
			_, _ = io.Copy(io.Discard, io.LimitReader(part, 1<<20))
			_ = part.Close()
		}
	}

	if tmpPath == "" {
		writeError(w, http.StatusBadRequest, "missing multipart field 'file'")
		return
	}

	if onConflict == "" {
		onConflict = "rename"
	}
	if onConflict != "rename" && onConflict != "replace" && onConflict != "reject" {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("unsupported on_conflict %q (expected rename, replace, or reject)", onConflict))
		return
	}

	zr, err := zip.OpenReader(tmpPath)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid zip archive: "+err.Error())
		return
	}
	defer zr.Close()

	if len(zr.File) > maxJobImportZipEntries {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("zip archive exceeds maximum %d entries", maxJobImportZipEntries))
		return
	}

	entryMap, err := indexImportZIPEntries(zr.File)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	// 1. Validate optional schema.json
	if schemaFile, ok := entryMap["schema.json"]; ok {
		rawSchema, err := readZipEntryBounded(schemaFile, maxJobImportMetaFileBytes)
		if err != nil {
			writeError(w, http.StatusBadRequest, "read schema.json: "+err.Error())
			return
		}
		var schemaDoc struct {
			SchemaVersion string `json:"schema_version"`
		}
		if err := json.Unmarshal(rawSchema, &schemaDoc); err != nil {
			writeError(w, http.StatusBadRequest, "parse schema.json: "+err.Error())
			return
		}
		if sv := strings.TrimSpace(schemaDoc.SchemaVersion); sv != "" && sv != exportSchemaVersion {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("unsupported export schema_version %q (expected %q)", sv, exportSchemaVersion))
			return
		}
	}

	// 2. Parse required job.json
	jobFile, ok := entryMap["job.json"]
	if !ok {
		writeError(w, http.StatusBadRequest, "archive is missing required job.json (not a PrismBench export bundle)")
		return
	}
	rawJob, err := readZipEntryBounded(jobFile, maxJobImportMetaFileBytes)
	if err != nil {
		writeError(w, http.StatusBadRequest, "read job.json: "+err.Error())
		return
	}
	var job domain.Job
	if err := json.Unmarshal(rawJob, &job); err != nil {
		writeError(w, http.StatusBadRequest, "parse job.json: "+err.Error())
		return
	}

	// 3. Parse required trials.jsonl
	trialsFile, ok := entryMap["trials.jsonl"]
	if !ok {
		writeError(w, http.StatusBadRequest, "archive is missing required trials.jsonl")
		return
	}
	trials, err := readZipJSONLines[domain.Trial](trialsFile, maxJobImportMetaFileBytes)
	if err != nil {
		writeError(w, http.StatusBadRequest, "parse trials.jsonl: "+err.Error())
		return
	}

	// 4. Parse optional manifest.lock.json, experiment.yaml, observations, comparisons, deliverables
	if mfFile, ok := entryMap["manifest.lock.json"]; ok && job.Manifest == nil {
		if rawMF, err := readZipEntryBounded(mfFile, maxJobImportMetaFileBytes); err == nil {
			var mf domain.ManifestLock
			if json.Unmarshal(rawMF, &mf) == nil {
				job.Manifest = &mf
			}
		}
	}
	if yamlFile, ok := entryMap["experiment.yaml"]; ok && strings.TrimSpace(job.ExperimentYAML) == "" {
		if rawYAML, err := readZipEntryBounded(yamlFile, maxJobImportMetaFileBytes); err == nil {
			job.ExperimentYAML = string(rawYAML)
		}
	}

	var observations []domain.Observation
	if obsFile, ok := entryMap["observations.jsonl"]; ok {
		observations, err = readZipJSONLines[domain.Observation](obsFile, maxJobImportMetaFileBytes)
		if err != nil {
			writeError(w, http.StatusBadRequest, "parse observations.jsonl: "+err.Error())
			return
		}
	}

	var comparisons []domain.Comparison
	if cmpFile, ok := entryMap["comparisons.jsonl"]; ok {
		comparisons, err = readZipJSONLines[domain.Comparison](cmpFile, maxJobImportMetaFileBytes)
		if err != nil {
			writeError(w, http.StatusBadRequest, "parse comparisons.jsonl: "+err.Error())
			return
		}
	}

	var deliverables []domain.Deliverable
	if dlvFile, ok := entryMap["deliverables.jsonl"]; ok {
		deliverables, err = readZipJSONLines[domain.Deliverable](dlvFile, maxJobImportMetaFileBytes)
		if err != nil {
			writeError(w, http.StatusBadRequest, "parse deliverables.jsonl: "+err.Error())
			return
		}
	}

	// 5. Resolve target Job ID and conflict policy
	origJobID := strings.TrimSpace(job.ID)
	_, hasAggregateJSON := entryMap["aggregate.json"]
	isAggregate := hasAggregateJSON ||
		origJobID == "aggregate" ||
		(job.Extra != nil && job.Extra["aggregated_job_ids"] != nil)

	targetJobID := origJobID
	if isAggregate && (targetJobID == "" || targetJobID == "aggregate" || !validImportIDRe.MatchString(targetJobID)) {
		targetJobID = newImportedJobID(true)
	} else if targetJobID == "" || !validImportIDRe.MatchString(targetJobID) {
		targetJobID = newImportedJobID(false)
	}

	replaceExisting := false
	existingJob, err := s.store.GetJob(ctx, targetJobID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "check existing job: "+err.Error())
		return
	}
	if existingJob != nil {
		switch onConflict {
		case "reject":
			writeError(w, http.StatusConflict, fmt.Sprintf("job %q already exists (use on_conflict=rename or replace)", targetJobID))
			return
		case "replace":
			if existingJob.Status == domain.StatusRunning ||
				existingJob.Status == domain.StatusPending ||
				existingJob.Status == domain.StatusPaused ||
				(s.reconciler != nil && s.reconciler.IsJobActive(targetJobID)) {
				writeError(w, http.StatusConflict, fmt.Sprintf("cannot replace active job %q (status=%s)", targetJobID, existingJob.Status))
				return
			}
			replaceExisting = true
		default: // rename
			targetJobID = newImportedJobID(isAggregate)
		}
	}

	// Ensure newly generated ID does not somehow collide
	for tries := 0; tries < 5 && !replaceExisting; tries++ {
		check, err := s.store.GetJob(ctx, targetJobID)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "verify target job id: "+err.Error())
			return
		}
		if check == nil {
			break
		}
		targetJobID = newImportedJobID(isAggregate)
	}

	// 6. Decide whether trial IDs need remapping
	needRemapTrials := targetJobID != origJobID || isAggregate
	origTrialIDs := make([]string, 0, len(trials))
	seenArchiveTrialIDs := make(map[string]bool, len(trials))
	for _, tr := range trials {
		tid := strings.TrimSpace(tr.ID)
		if tid == "" || !validImportIDRe.MatchString(tid) || seenArchiveTrialIDs[tid] {
			needRemapTrials = true
		}
		seenArchiveTrialIDs[tid] = true
		if tid != "" {
			origTrialIDs = append(origTrialIDs, tid)
		}
	}

	if !needRemapTrials && len(origTrialIDs) > 0 {
		existingTrialIDs, err := s.store.ExistingTrialIDs(ctx, origTrialIDs)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		if len(existingTrialIDs) > 0 {
			if replaceExisting {
				// Allow keeping trial IDs only if every existing colliding trial belongs to targetJobID
				ownTrials, err := s.store.ListTrialsByJob(ctx, targetJobID)
				if err != nil {
					writeError(w, http.StatusInternalServerError, "list existing job trials: "+err.Error())
					return
				}
				ownSet := make(map[string]bool, len(ownTrials))
				for _, ot := range ownTrials {
					ownSet[ot.ID] = true
				}
				for tid := range existingTrialIDs {
					if !ownSet[tid] {
						needRemapTrials = true
						break
					}
				}
			} else {
				needRemapTrials = true
			}
		}
	}

	// 7. Prepare remapped trials and trace lookup keys
	type traceSource struct {
		newTrialID   string
		newAttemptID string
		keys         []string // priority order of traces/<key>/ prefixes in ZIP
	}
	traceSources := make([]traceSource, 0, len(trials))
	origPairToNew := make(map[string]string, len(trials))
	origIDToNew := make(map[string]string, len(trials))
	validNewTrialIDs := make(map[string]bool, len(trials))

	idSuffix := importedTrialPrefixSuffix(targetJobID)
	usedNewTrialIDs := make(map[string]bool, len(trials))

	for i := range trials {
		tr := &trials[i]
		origTID := strings.TrimSpace(tr.ID)
		origTJID := strings.TrimSpace(tr.JobID)

		newTID := origTID
		if needRemapTrials {
			newTID = fmt.Sprintf("tr_%s_%03d", idSuffix, i+1)
			for usedNewTrialIDs[newTID] {
				newTID = fmt.Sprintf("tr_%s_%s", idSuffix, shortRandHex(6))
			}
		}
		usedNewTrialIDs[newTID] = true
		validNewTrialIDs[newTID] = true

		if origTID != "" {
			if _, exists := origIDToNew[origTID]; !exists {
				origIDToNew[origTID] = newTID
			}
			if origTJID != "" {
				origPairToNew[origTJID+"\x00"+origTID] = newTID
			}
		}

		// Record trace lookup keys matching both single-job and aggregate ZIP conventions
		var keys []string
		if origTJID != "" && origTID != "" {
			keys = append(keys, origTJID+"__"+origTID)
		}
		if origTID != "" {
			keys = append(keys, origTID)
		}
		newAttemptID := store.NewAttemptID()
		traceSources = append(traceSources, traceSource{
			newTrialID:   newTID,
			newAttemptID: newAttemptID,
			keys:         keys,
		})

		// Normalize non-terminal trial statuses so imported snapshots never appear running
		if !isTerminalStatus(tr.Status) {
			if tr.Extra == nil {
				tr.Extra = map[string]any{}
			}
			tr.Extra["imported_original_status"] = tr.Status
			tr.Status = domain.StatusCancelled
		}

		if needRemapTrials || origTID != newTID || (origTJID != "" && origTJID != targetJobID) {
			if tr.Extra == nil {
				tr.Extra = map[string]any{}
			}
			if origTID != "" {
				tr.Extra["imported_from_trial_id"] = origTID
			}
			if origTJID != "" {
				tr.Extra["imported_from_job_id"] = origTJID
			}
		}

		tr.ID = newTID
		tr.JobID = targetJobID
		tr.ActiveAttemptID = newAttemptID
		tr.AttemptNo = 1
		if s.artifacts != nil {
			tr.ArtifactDir = s.artifacts.AttemptDir(targetJobID, newAttemptID)
		} else {
			tr.ArtifactDir = ""
		}
	}

	resolveTrialRef := func(origJob, origTrial string) (string, bool) {
		if origJob != "" && origTrial != "" {
			if mapped, ok := origPairToNew[origJob+"\x00"+origTrial]; ok {
				return mapped, true
			}
		}
		if origTrial != "" {
			if mapped, ok := origIDToNew[origTrial]; ok {
				return mapped, true
			}
			if validNewTrialIDs[origTrial] {
				return origTrial, true
			}
		}
		return "", false
	}

	// 8. Remap observations, comparisons, and deliverables
	importedObs := make([]domain.Observation, 0, len(observations))
	seenObsIDs := make(map[string]bool, len(observations))
	for _, o := range observations {
		mappedTID, ok := resolveTrialRef(strings.TrimSpace(o.JobID), strings.TrimSpace(o.TrialID))
		if !ok {
			continue
		}
		o.TrialID = mappedTID
		o.AttemptID = ""
		o.JobID = targetJobID
		if needRemapTrials || o.ID == "" || seenObsIDs[o.ID] {
			o.ID = "obs_" + shortRandHex(10)
		}
		seenObsIDs[o.ID] = true
		importedObs = append(importedObs, o)
	}

	importedCmps := make([]domain.Comparison, 0, len(comparisons))
	seenCmpIDs := make(map[string]bool, len(comparisons))
	for _, c := range comparisons {
		origCmpJob := strings.TrimSpace(c.JobID)
		if c.TrialAID != "" {
			if mappedA, ok := resolveTrialRef(origCmpJob, strings.TrimSpace(c.TrialAID)); ok {
				c.TrialAID = mappedA
			}
		}
		if c.TrialBID != "" {
			if mappedB, ok := resolveTrialRef(origCmpJob, strings.TrimSpace(c.TrialBID)); ok {
				c.TrialBID = mappedB
			}
		}
		if len(c.Ranking) > 0 {
			remappedRanking := make([]string, 0, len(c.Ranking))
			for _, rk := range c.Ranking {
				if mapped, ok := resolveTrialRef(origCmpJob, strings.TrimSpace(rk)); ok {
					remappedRanking = append(remappedRanking, mapped)
				} else {
					remappedRanking = append(remappedRanking, rk)
				}
			}
			c.Ranking = remappedRanking
		}
		c.JobID = targetJobID
		if needRemapTrials || c.ID == "" || seenCmpIDs[c.ID] {
			c.ID = "cmp_" + shortRandHex(10)
		}
		seenCmpIDs[c.ID] = true
		importedCmps = append(importedCmps, c)
	}

	importedDlvs := make([]domain.Deliverable, 0, len(deliverables))
	seenDlvIDs := make(map[string]bool, len(deliverables))
	for _, d := range deliverables {
		origTID := strings.TrimSpace(d.TrialID)
		mappedTID, ok := resolveTrialRef(strings.TrimSpace(d.JobID), origTID)
		if !ok {
			continue
		}
		if origTID != "" && mappedTID != origTID && strings.Contains(d.PreviewURL, "/previews/"+origTID+"/") {
			d.PreviewURL = strings.Replace(d.PreviewURL, "/previews/"+origTID+"/", "/previews/"+mappedTID+"/", 1)
		}
		d.TrialID = mappedTID
		d.AttemptID = ""
		d.JobID = targetJobID
		if needRemapTrials || d.ID == "" || seenDlvIDs[d.ID] {
			d.ID = "dlv_" + shortRandHex(10)
		}
		seenDlvIDs[d.ID] = true
		importedDlvs = append(importedDlvs, d)
	}

	// 9. Finalize job metadata
	now := time.Now().UTC()
	job.ID = targetJobID
	if nameOverride != "" {
		job.Name = nameOverride
	}
	if strings.TrimSpace(job.Name) == "" {
		if uploadFilename != "" {
			job.Name = archiveStem(uploadFilename)
		}
		if strings.TrimSpace(job.Name) == "" {
			job.Name = targetJobID
		}
	}
	if !isTerminalStatus(job.Status) {
		job.Status = deriveTerminalJobStatus(trials)
	}
	if job.Mode == "" {
		job.Mode = "docker"
	}
	if job.CreatedAt.IsZero() {
		job.CreatedAt = now
	}
	if job.Extra == nil {
		job.Extra = map[string]any{}
	}
	job.Extra["imported"] = true
	job.Extra["imported_at"] = now.Format(time.RFC3339Nano)
	if origJobID != "" {
		job.Extra["imported_from_job_id"] = origJobID
	}
	if uploadFilename != "" {
		job.Extra["imported_filename"] = uploadFilename
	}
	if isAggregate {
		job.Extra["imported_aggregated"] = true
	}

	// 10. If replacing an existing job, remove the old one now that validation has succeeded
	if replaceExisting {
		if s.liveSync != nil {
			s.liveSync.CancelJob(targetJobID)
		}
		if _, err := s.store.DeleteJob(ctx, targetJobID); err != nil {
			writeError(w, http.StatusInternalServerError, "delete existing job for replace: "+err.Error())
			return
		}
		if s.artifacts != nil {
			_ = os.RemoveAll(s.artifacts.JobDir(targetJobID))
		}
	}

	// 11. Extract trace files & artifacts to data/runs/<targetJobID>/
	var jobArtifactDir string
	if s.artifacts != nil {
		jobArtifactDir = s.artifacts.JobDir(targetJobID)
	}
	cleanupArtifacts := func() {
		if jobArtifactDir != "" {
			_ = os.RemoveAll(jobArtifactDir)
		}
	}

	traceFilesImported := 0
	if s.artifacts != nil {
		if err := s.artifacts.WriteJobArtifacts(targetJobID, job.ExperimentYAML, job.Manifest); err != nil {
			cleanupArtifacts()
			writeError(w, http.StatusInternalServerError, "write job artifacts: "+err.Error())
			return
		}

		// Group trace entries in the ZIP by their traceKey (<dir> in traces/<dir>/<file>)
		tracesByKey := make(map[string][]*zip.File)
		for relPath, zf := range entryMap {
			if !strings.HasPrefix(relPath, "traces/") {
				continue
			}
			rest := strings.TrimPrefix(relPath, "traces/")
			slashIdx := strings.IndexByte(rest, '/')
			if slashIdx <= 0 || slashIdx >= len(rest)-1 {
				continue
			}
			key := rest[:slashIdx]
			sub := rest[slashIdx+1:]
			// Only allow flat trace/reward files inside traces/<key>/
			if strings.Contains(sub, "/") || !isAllowedImportTraceFile(sub) {
				continue
			}
			tracesByKey[key] = append(tracesByKey[key], zf)
		}

		var totalExtracted int64
		for _, src := range traceSources {
			var matchedFiles []*zip.File
			for _, k := range src.keys {
				if files, ok := tracesByKey[k]; ok && len(files) > 0 {
					matchedFiles = files
					break
				}
			}
			if len(matchedFiles) == 0 {
				continue
			}
			attemptDir := s.artifacts.AttemptDir(targetJobID, src.newAttemptID)
			if err := os.MkdirAll(attemptDir, 0o755); err != nil {
				cleanupArtifacts()
				writeError(w, http.StatusInternalServerError, "create attempt artifact dir: "+err.Error())
				return
			}
			hasUnifiedEvents := false
			var legacyTraceFiles []*zip.File
			for _, zf := range matchedFiles {
				fname := path.Base(strings.ReplaceAll(zf.Name, "\\", "/"))
				switch fname {
				case "events.jsonl":
					hasUnifiedEvents = true
					dstPath := filepath.Join(attemptDir, "events.jsonl")
					written, err := copyZipEntryToFile(zf, dstPath, maxJobImportExtractedBytes-totalExtracted)
					if err != nil {
						cleanupArtifacts()
						writeError(w, http.StatusBadRequest, fmt.Sprintf("extract %s: %v", fname, err))
						return
					}
					totalExtracted += written
					traceFilesImported++
				case "reward.json":
					dstPath := filepath.Join(attemptDir, "reward.json")
					written, err := copyZipEntryToFile(zf, dstPath, maxJobImportExtractedBytes-totalExtracted)
					if err != nil {
						cleanupArtifacts()
						writeError(w, http.StatusBadRequest, fmt.Sprintf("extract %s: %v", fname, err))
						return
					}
					totalExtracted += written
					traceFilesImported++
				default:
					legacyTraceFiles = append(legacyTraceFiles, zf)
				}
			}
			// If the archive only contained legacy split {llm,tool,net}_trace.jsonl,
			// merge them chronologically into unified v2 <attemptDir>/events.jsonl.
			if !hasUnifiedEvents && len(legacyTraceFiles) > 0 {
				merged, written, mErr := mergeLegacyZipTracesToEvents(legacyTraceFiles, src.newTrialID, src.newAttemptID, maxJobImportExtractedBytes-totalExtracted)
				if mErr != nil {
					cleanupArtifacts()
					writeError(w, http.StatusBadRequest, fmt.Sprintf("merge legacy traces: %v", mErr))
					return
				}
				totalExtracted += written
				traceFilesImported += len(legacyTraceFiles)
				if len(merged) > 0 {
					if data, err := marshalJSONLines(merged); err == nil {
						if err := os.WriteFile(filepath.Join(attemptDir, "events.jsonl"), data, 0o644); err != nil {
							cleanupArtifacts()
							writeError(w, http.StatusInternalServerError, "write merged events.jsonl: "+err.Error())
							return
						}
					}
				}
			}
		}
	}

	// 12. Atomically insert job + trials + deliverables + observations + comparisons into SQLite
	if err := s.store.ImportJobBundle(ctx, &store.ImportedJobBundle{
		Job:          &job,
		Trials:       trials,
		Deliverables: importedDlvs,
		Observations: importedObs,
		Comparisons:  importedCmps,
	}); err != nil {
		cleanupArtifacts()
		writeError(w, http.StatusInternalServerError, "persist imported job: "+err.Error())
		return
	}

	projected, err := s.store.GetJob(ctx, targetJobID)
	if err == nil && projected != nil {
		job = *projected
	}
	if freshTrials, tErr := s.store.ListTrialsByJob(ctx, targetJobID); tErr == nil && len(freshTrials) > 0 {
		trials = freshTrials
	}

	// 13. Sync metadata files into data/runs/<targetJobID>/ so PrismTraj zero-copy local mount works immediately
	if s.artifacts != nil {
		if bundle, _, bErr := s.collectJobExportBundle(ctx, targetJobID); bErr == nil && bundle != nil {
			_ = syncJobMetadataToDisk(s.artifacts.JobDir(targetJobID), bundle)
		}
	}

	writeJSON(w, http.StatusCreated, importJobResponse{
		Job:    &job,
		Trials: trials,
		Summary: importJobSummary{
			OriginalJobID:        origJobID,
			ImportedJobID:        targetJobID,
			RemappedIDs:          needRemapTrials || targetJobID != origJobID,
			IsAggregate:          isAggregate,
			ReplacedExisting:     replaceExisting,
			TrialsImported:       len(trials),
			TraceFilesImported:   traceFilesImported,
			ObservationsImported: len(importedObs),
			ComparisonsImported:  len(importedCmps),
			DeliverablesImported: len(importedDlvs),
		},
	})
}

func indexImportZIPEntries(files []*zip.File) (map[string]*zip.File, error) {
	rawMap := make(map[string]*zip.File, len(files))
	for _, f := range files {
		if f.FileInfo().IsDir() {
			continue
		}
		if f.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("zip archive contains disallowed symlink %q", f.Name)
		}
		norm, err := sanitizeImportZipEntryPath(f.Name)
		if err != nil {
			return nil, err
		}
		if norm == "" {
			continue
		}
		rawMap[norm] = f
	}

	if _, hasRootJob := rawMap["job.json"]; hasRootJob {
		return rawMap, nil
	}

	// Support archives wrapped in a single top-level directory (e.g. my-export/job.json)
	var commonPrefix string
	allSharePrefix := len(rawMap) > 0
	for p := range rawMap {
		idx := strings.IndexByte(p, '/')
		if idx <= 0 {
			allSharePrefix = false
			break
		}
		prefix := p[:idx+1]
		if commonPrefix == "" {
			commonPrefix = prefix
		} else if commonPrefix != prefix {
			allSharePrefix = false
			break
		}
	}

	if allSharePrefix && commonPrefix != "" {
		stripped := make(map[string]*zip.File, len(rawMap))
		for p, f := range rawMap {
			sub := strings.TrimPrefix(p, commonPrefix)
			if sub != "" {
				stripped[sub] = f
			}
		}
		if _, hasJob := stripped["job.json"]; hasJob {
			return stripped, nil
		}
	}

	return rawMap, nil
}

func sanitizeImportZipEntryPath(raw string) (string, error) {
	if strings.ContainsRune(raw, '\x00') {
		return "", fmt.Errorf("zip entry contains NUL byte")
	}
	s := strings.ReplaceAll(strings.TrimSpace(raw), "\\", "/")
	if s == "" {
		return "", nil
	}
	if strings.HasPrefix(s, "/") || (len(s) >= 2 && s[1] == ':') {
		return "", fmt.Errorf("zip entry %q uses disallowed absolute path", raw)
	}
	parts := strings.Split(s, "/")
	cleaned := make([]string, 0, len(parts))
	for _, seg := range parts {
		if seg == "" || seg == "." {
			continue
		}
		if seg == ".." {
			return "", fmt.Errorf("zip entry %q attempts path traversal", raw)
		}
		cleaned = append(cleaned, seg)
	}
	if len(cleaned) == 0 {
		return "", nil
	}
	// Ignore macOS Finder metadata files
	if cleaned[0] == "__MACOSX" || cleaned[len(cleaned)-1] == ".DS_Store" || strings.HasPrefix(cleaned[len(cleaned)-1], "._") {
		return "", nil
	}
	return strings.Join(cleaned, "/"), nil
}

func readZipEntryBounded(f *zip.File, limit int64) ([]byte, error) {
	rc, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()

	data, err := io.ReadAll(io.LimitReader(rc, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("entry %q exceeds %d MiB metadata limit", f.Name, limit>>20)
	}
	return data, nil
}

func readZipJSONLines[T any](f *zip.File, limit int64) ([]T, error) {
	rc, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()

	lr := io.LimitReader(rc, limit+1)
	reader := bufio.NewReaderSize(lr, 128*1024)
	var out []T
	var totalBytes int64
	lineNo := 0
	for {
		line, readErr := reader.ReadBytes('\n')
		totalBytes += int64(len(line))
		if totalBytes > limit {
			return nil, fmt.Errorf("entry %q exceeds %d MiB metadata limit", f.Name, limit>>20)
		}
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 {
			lineNo++
			var item T
			if err := json.Unmarshal(trimmed, &item); err != nil {
				return nil, fmt.Errorf("line %d: %w", lineNo, err)
			}
			out = append(out, item)
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			return nil, readErr
		}
	}
	if out == nil {
		out = []T{}
	}
	return out, nil
}

func copyZipEntryToFile(f *zip.File, dstPath string, remainingBytes int64) (int64, error) {
	if remainingBytes < 0 {
		return 0, fmt.Errorf("archive exceeds maximum extracted size limit")
	}
	rc, err := f.Open()
	if err != nil {
		return 0, err
	}
	defer rc.Close()

	out, err := os.OpenFile(dstPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return 0, err
	}
	n, copyErr := io.Copy(out, io.LimitReader(rc, remainingBytes+1))
	closeErr := out.Close()
	if copyErr != nil {
		_ = os.Remove(dstPath)
		return n, copyErr
	}
	if closeErr != nil {
		_ = os.Remove(dstPath)
		return n, closeErr
	}
	if n > remainingBytes {
		_ = os.Remove(dstPath)
		return n, fmt.Errorf("archive exceeds maximum extracted size limit")
	}
	return n, nil
}

func isAllowedImportTraceFile(name string) bool {
	switch name {
	case "events.jsonl", "llm_trace.jsonl", "tool_trace.jsonl", "net_trace.jsonl", "reward.json":
		return true
	default:
		return strings.HasSuffix(name, "_trace.jsonl") && validImportIDRe.MatchString(name)
	}
}

func mergeLegacyZipTracesToEvents(files []*zip.File, trialID, attemptID string, maxBytes int64) ([]domain.TraceEvent, int64, error) {
	var all []domain.TraceEvent
	var totalBytes int64
	for _, zf := range files {
		raw, err := readZipEntryBounded(zf, maxBytes-totalBytes)
		if err != nil {
			return nil, totalBytes, err
		}
		totalBytes += int64(len(raw))
		fname := path.Base(strings.ReplaceAll(zf.Name, "\\", "/"))
		defaultStream := ""
		switch fname {
		case "llm_trace.jsonl":
			defaultStream = domain.StreamLLM
		case "tool_trace.jsonl":
			defaultStream = domain.StreamTool
		case "net_trace.jsonl":
			defaultStream = domain.StreamNet
		}
		for _, line := range bytes.Split(raw, []byte{'\n'}) {
			trimmed := bytes.TrimSpace(line)
			if len(trimmed) == 0 {
				continue
			}
			var ev domain.TraceEvent
			if uErr := json.Unmarshal(trimmed, &ev); uErr != nil {
				continue
			}
			if ev.Stream == "" {
				ev.Stream = defaultStream
			}
			ev.TrialID = trialID
			ev.AttemptID = attemptID
			all = append(all, ev)
		}
	}
	sort.SliceStable(all, func(i, j int) bool {
		if !all[i].TS.Equal(all[j].TS) {
			return all[i].TS.Before(all[j].TS)
		}
		return all[i].Seq < all[j].Seq
	})
	for i := range all {
		all[i].Seq = int64(i + 1)
	}
	return all, totalBytes, nil
}

func isTerminalStatus(st string) bool {
	return st == domain.StatusCompleted || st == domain.StatusFailed || st == domain.StatusCancelled
}

func deriveTerminalJobStatus(trials []domain.Trial) string {
	if len(trials) == 0 {
		return domain.StatusCompleted
	}
	anyFailed := false
	allCompleted := true
	for _, tr := range trials {
		if tr.Status == domain.StatusFailed {
			anyFailed = true
		}
		if tr.Status != domain.StatusCompleted {
			allCompleted = false
		}
	}
	if allCompleted {
		return domain.StatusCompleted
	}
	if anyFailed {
		return domain.StatusFailed
	}
	return domain.StatusCancelled
}

func newImportedJobID(isAggregate bool) string {
	if isAggregate {
		return "job_agg_" + shortRandHex(8)
	}
	return "job_imp_" + shortRandHex(8)
}

func importedTrialPrefixSuffix(jobID string) string {
	s := strings.TrimPrefix(jobID, "job_")
	s = sanitizeFilenameSegment(s)
	if s == "" {
		return shortRandHex(8)
	}
	return s
}

func shortRandHex(n int) string {
	raw := strings.ReplaceAll(uuid.NewString(), "-", "")
	if n <= 0 || n >= len(raw) {
		return raw
	}
	return raw[:n]
}
