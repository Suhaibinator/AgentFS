package gh

// Owner: G4 (runs + api). gh run view --log and --log-failed.
//
// Log segment selection, archive file matching and the line format port
// GitHub CLI v2.106.1 (MIT License, Copyright (c) 2019 GitHub Inc.,
// github.com/cli/cli pkg/cmd/run/view/logs.go and view.go). The archive is
// read in memory, never cached on the host, and decompression and output
// are bounded by inv.MaxOutput().

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode/utf16"

	"github.com/Suhaibinator/AgentFS/scm"
)

// maxAPILogFetchers is gh's limit on job logs fetched individually.
const maxAPILogFetchers = 25

// maxArchiveEntries bounds the entries read from a log archive.
const maxArchiveEntries = 20000

var errTooManyAPILogFetchers = errors.New("too many missing logs")

// errLogOutputCapped stops log output at the host's limit.
var errLogOutputCapped = errors.New("log output limit reached")

type logSegment struct {
	job  *scm.Job
	step *scm.Step
	// file is the archive entry; nil means the job log endpoint.
	file *zip.File
}

type zipLogMap struct {
	jobs  map[int64]*zip.File
	steps map[string]*zip.File
}

func (l *zipLogMap) forStep(jobID int64, number int) (*zip.File, bool) {
	f, ok := l.steps[fmt.Sprintf("%d/%d", jobID, number)]
	return f, ok
}

const jobNameMaxLength = 90

// logFileJobName is gh's getJobNameForLogFilename.
func logFileJobName(name string) string {
	name = strings.ReplaceAll(name, "/", "")
	name = strings.ReplaceAll(name, ":", "")
	return truncateAsUTF16(name, jobNameMaxLength)
}

// truncateAsUTF16 truncates as the C# log server does, in UTF-16 code units.
func truncateAsUTF16(s string, limit int) string {
	encoded := utf16.Encode([]rune(s))
	if len(encoded) > limit {
		s = string(utf16.Decode(encoded[:limit]))
	}
	return strings.TrimSpace(s)
}

func getZipLogMap(zr *zip.Reader, jobs []scm.Job) *zipLogMap {
	zlm := &zipLogMap{jobs: map[int64]*zip.File{}, steps: map[string]*zip.File{}}
	if zr == nil {
		return zlm
	}
	match := func(re *regexp.Regexp) *zip.File {
		for _, f := range zr.File {
			if re.MatchString(f.Name) {
				return f
			}
		}
		return nil
	}
	for _, job := range jobs {
		name := regexp.QuoteMeta(logFileJobName(job.Name))
		if f := match(regexp.MustCompile(`^\d+_` + name + `\.txt$`)); f != nil {
			zlm.jobs[job.ID] = f
		} else if f := match(regexp.MustCompile(`^-\d+_` + name + `\.txt$`)); f != nil {
			zlm.jobs[job.ID] = f
		}
		for _, step := range job.Steps {
			if f := match(regexp.MustCompile(fmt.Sprintf(`^%s\/%d_.*\.txt$`, name, step.Number))); f != nil {
				zlm.steps[fmt.Sprintf("%d/%d", job.ID, step.Number)] = f
			}
		}
	}
	return zlm
}

// populateLogSegments is gh's: step logs from the archive when it has any
// for a job, else the job's archive log, else its log endpoint.
func populateLogSegments(jobs []scm.Job, zlm *zipLogMap, onlyFailed bool) ([]logSegment, error) {
	segments := make([]logSegment, 0, len(jobs))
	apiFetchers := 0
	for i := range jobs {
		job := &jobs[i]
		if job.Conclusion == "skipped" {
			continue
		}
		if onlyFailed && !isFailure(job.Conclusion) {
			continue
		}
		stepLogAvailable := slices.ContainsFunc(job.Steps, func(step scm.Step) bool {
			_, ok := zlm.forStep(job.ID, step.Number)
			return ok
		})
		if stepLogAvailable {
			steps := slices.Clone(job.Steps)
			sort.SliceStable(steps, func(a, b int) bool { return steps[a].Number < steps[b].Number })
			for j := range steps {
				step := &steps[j]
				if onlyFailed && !isFailure(step.Conclusion) {
					continue
				}
				f, ok := zlm.forStep(job.ID, step.Number)
				if !ok {
					continue
				}
				segments = append(segments, logSegment{job: job, step: step, file: f})
			}
			continue
		}
		segment := logSegment{job: job}
		if f, ok := zlm.jobs[job.ID]; ok {
			segment.file = f
		} else {
			apiFetchers++
		}
		segments = append(segments, segment)
		if apiFetchers > maxAPILogFetchers {
			return nil, errTooManyAPILogFetchers
		}
	}
	return segments, nil
}

// cappedOutput counts output against the host's limit.
type cappedOutput struct {
	w         io.Writer
	remaining int64
}

func (c *cappedOutput) Write(p []byte) (int, error) {
	if int64(len(p)) > c.remaining {
		n, _ := c.w.Write(p[:c.remaining])
		c.remaining = 0
		return n, errLogOutputCapped
	}
	n, err := c.w.Write(p)
	c.remaining -= int64(n)
	return n, err
}

func (v *runView) showLogs(ctx context.Context, onlyFailed bool) error {
	run, inv := v.run, v.inv
	if v.selectedJob != nil && v.selectedJob.Status != runCompleted {
		return fmt.Errorf("job %d is still in progress; logs will be available when it is complete", v.selectedJob.ID)
	}
	if run.Status != runCompleted {
		return fmt.Errorf("run %d is still in progress; logs will be available when it is complete", run.ID)
	}
	limit := inv.MaxOutput()
	var zr *zip.Reader
	archive, err := v.reader.RunLog(ctx, v.repo.FullName(), run.ID, v.attempt, limit)
	switch {
	case errors.Is(err, scm.ErrLogTooLarge):
		// Fall back to the job log endpoint for every job.
	case errNotFound(err):
		return errors.New("failed to get run log: log not found")
	case err != nil:
		return fmt.Errorf("failed to get run log: %w", err)
	default:
		if zr, err = zip.NewReader(bytes.NewReader(archive), int64(len(archive))); err != nil {
			return fmt.Errorf("failed to get run log: %w", err)
		}
		if len(zr.File) > maxArchiveEntries {
			zr = nil
		}
	}
	segments, err := populateLogSegments(v.jobs, getZipLogMap(zr, v.jobs), onlyFailed)
	if err != nil {
		if errors.Is(err, errTooManyAPILogFetchers) {
			return errors.New("too many API requests needed to fetch logs; try narrowing down to a specific job with the `--job` option")
		}
		return err
	}
	out := &cappedOutput{w: inv.Stdout, remaining: limit}
	if err := v.displayLogSegments(ctx, out, segments); err != nil {
		if !errors.Is(err, errLogOutputCapped) {
			return err
		}
		fmt.Fprintf(inv.Stderr, "gh: log output truncated at %d bytes; use --job or --log-failed to narrow it\n", limit)
	}
	if v.exitStatus && isFailure(run.Conclusion) {
		return ErrSilent
	}
	return nil
}

func (v *runView) displayLogSegments(ctx context.Context, out *cappedOutput, segments []logSegment) error {
	for _, segment := range segments {
		if err := ctx.Err(); err != nil {
			return err
		}
		stepName := "UNKNOWN STEP"
		if segment.step != nil {
			stepName = segment.step.Name
		}
		prefix := fmt.Sprintf("%s\t%s\t", segment.job.Name, stepName)
		// Reading at most one byte beyond the remaining output bounds
		// decompression as well as output.
		budget := out.remaining + 1
		var r io.Reader
		if segment.file != nil {
			rc, err := segment.file.Open()
			if err != nil {
				return err
			}
			r = io.LimitReader(rc, budget)
			err = copyLogWithLinePrefix(out, r, prefix)
			rc.Close()
			if err != nil {
				return err
			}
			continue
		}
		data, truncated, err := v.reader.JobLog(ctx, v.repo.FullName(), segment.job.ID, budget)
		if err != nil {
			if errNotFound(err) {
				return fmt.Errorf("log not found: %v", segment.job.ID)
			}
			return err
		}
		if err := copyLogWithLinePrefix(out, bytes.NewReader(data), prefix); err != nil {
			return err
		}
		if truncated {
			return errLogOutputCapped
		}
	}
	return nil
}

// copyLogWithLinePrefix prints each sanitized line after prefix.
func copyLogWithLinePrefix(w io.Writer, r io.Reader, prefix string) error {
	reader := bufio.NewReader(r)
	for {
		line, err := reader.ReadString('\n')
		if len(line) > 0 {
			line = strings.TrimSuffix(line, "\n")
			line = strings.TrimSuffix(line, "\r")
			if _, werr := fmt.Fprintf(w, "%s%s\n", prefix, sanitizeText(line)); werr != nil {
				return werr
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}
