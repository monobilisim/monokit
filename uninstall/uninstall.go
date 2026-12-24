package uninstall

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/monobilisim/monokit/common"
	"github.com/rs/zerolog/log"
)

type Project struct {
	ID          int       `json:"id"`
	Name        string    `json:"name"`
	Identifier  string    `json:"identifier"`
	Description string    `json:"description"`
	Status      int       `json:"status"`
	CreatedOn   time.Time `json:"created_on"`
}

type RedmineResponse struct {
	Projects   []Project `json:"projects"`
	TotalCount int       `json:"total_count"`
	Offset     int       `json:"offset"`
	Limit      int       `json:"limit"`
}

type ProjectResponse struct {
	Project Project `json:"project"`
}

// Project::STATUS_CLOSED in Redmine.
const redmineProjectStatusClosed = 5

// Redmine identifiers only use these characters; numeric ids match too.
var redmineIdentifierRe = regexp.MustCompile(`^[a-z0-9_-]+$`)

var ProjectIdentifier string

const (
	checkDir  = "/tmp/mono"
	checkFile = checkDir + "/uninstall_check"
)

// projectCacheFile remembers which candidate resolved to a project, so the
// daily check costs one request instead of one per candidate. Var for tests.
var projectCacheFile = checkDir + "/uninstall_project"

// After this long the full candidate list is tried again, so a more specific
// project created later (e.g. "acme-web" after "acme") is still noticed.
const projectCacheMaxAge = 7 * 24 * time.Hour

func Uninstall() {
	common.Init()

	// Every removal step below is for Linux/FreeBSD (crontab, PAM, systemd,
	// /usr/local/bin). On Windows they would all fail, the host would be told
	// monokit was uninstalled while nothing was removed, and the exit would
	// stop the requested command, or the monokit-daemon service, from running.
	if runtime.GOOS == "windows" {
		return
	}

	if err := os.MkdirAll(checkDir, 0755); err != nil {
		log.Error().Err(err).Msg("Failed to create check directory")
	}

	info, err := os.Stat(checkFile)
	if err == nil {
		if time.Since(info.ModTime()) < 24*time.Hour {
			return
		}
	}

	if err := os.WriteFile(checkFile, []byte(time.Now().String()), 0644); err != nil {
		log.Error().Err(err).Msg("Failed to update check file timestamp")
	}

	if isProjectInactive() {
		notify("Uninstalling monokit for host " + common.Config.Identifier)
		removeCron()
		removeFromSSHD()
		removeShutdownNotifier()
		deleteMonokit()
		notify("monokit uninstallation for host " + common.Config.Identifier + " completed.")
		os.Exit(0)
	}
}

// isProjectInactive reports whether the Redmine project this host belongs to is
// closed. It looks the project up directly and only scans every closed project
// when a lookup is inconclusive. Errors mean "not inactive": uninstalling is
// destructive, so it must only happen on a definite answer.
func isProjectInactive() bool {
	client := &http.Client{Timeout: 30 * time.Second}
	candidates := projectCandidates()

	if cached := readCachedProject(candidates); cached != "" {
		project, statusCode, err := fetchProject(client, cached)
		switch {
		case err != nil:
			log.Error().Err(err).Str("project", cached).Msg("Failed to get the project from redmine for host " + common.Config.Identifier + " while uninstalling monokit.")
			return false
		case statusCode == http.StatusOK:
			return isClosed(project)
		}
		// Renamed, deleted or inconclusive: look the project up from scratch.
		os.Remove(projectCacheFile)
	}

	for _, candidate := range candidates {
		project, statusCode, err := fetchProject(client, candidate)
		switch {
		case err != nil:
			log.Error().Err(err).Str("project", candidate).Msg("Failed to get the project from redmine for host " + common.Config.Identifier + " while uninstalling monokit.")
			return false
		case statusCode == http.StatusNotFound:
			continue
		case statusCode != http.StatusOK:
			// 403 comes from Redmine for archived projects or from the load
			// balancer when the endpoint is not allowed, so the answer is unknown.
			log.Warn().Int("statusCode", statusCode).Str("project", candidate).Msg("Project lookup was inconclusive for host " + common.Config.Identifier + ", scanning closed projects instead.")
			return scanClosedProjects(client)
		}

		// The first project that exists decides, even if a shorter prefix
		// belongs to an unrelated closed project.
		writeCachedProject(candidate)
		return isClosed(project)
	}

	return false
}

func isClosed(project *Project) bool {
	if project.Status != redmineProjectStatusClosed {
		return false
	}
	ProjectIdentifier = project.Identifier
	return true
}

// readCachedProject returns the candidate that resolved last time, or "" when
// there is none, it is too old, or the config no longer yields it.
func readCachedProject(candidates []string) string {
	info, err := os.Stat(projectCacheFile)
	if err != nil || time.Since(info.ModTime()) > projectCacheMaxAge {
		return ""
	}
	data, err := os.ReadFile(projectCacheFile)
	if err != nil {
		return ""
	}
	cached := strings.TrimSpace(string(data))
	for _, c := range candidates {
		if c == cached {
			return cached
		}
	}
	return ""
}

func writeCachedProject(candidate string) {
	if err := os.WriteFile(projectCacheFile, []byte(candidate+"\n"), 0644); err != nil {
		log.Warn().Err(err).Msg("Failed to cache the redmine project for the uninstall check")
	}
}

// projectCandidates returns the identifiers this host's Redmine project may
// have, most specific first: redmine.project_id, prefixes of the host
// identifier (longest first), then the streams of the alarm webhooks. Streams
// come last because they are chosen for Zulip, not Redmine: a shared stream
// that happens to match an unrelated closed project must not decide.
func projectCandidates() []string {
	raw := []string{strings.TrimSpace(common.Config.Redmine.Project_id)}

	parts := strings.Split(common.Config.Identifier, "-")
	for i := len(parts); i > 0; i-- {
		raw = append(raw, strings.Join(parts[:i], "-"))
	}

	for _, webhook := range common.Config.Alarm.Webhook_urls {
		if u, err := url.Parse(webhook); err == nil {
			raw = append(raw, u.Query().Get("stream"))
		}
	}

	seen := make(map[string]bool)
	var candidates []string
	for _, c := range raw {
		if !redmineIdentifierRe.MatchString(c) || seen[c] {
			continue
		}
		seen[c] = true
		candidates = append(candidates, c)
	}
	return candidates
}

// fetchProject gets a single project. The project is only returned with
// http.StatusOK; err is set when no usable answer came back.
func fetchProject(client *http.Client, identifier string) (*Project, int, error) {
	req, err := newRedmineRequest("/projects/" + url.PathEscape(identifier) + ".json")
	if err != nil {
		return nil, 0, err
	}

	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, resp.StatusCode, nil
	}

	var result ProjectResponse
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, resp.StatusCode, fmt.Errorf("failed to parse project JSON: %w", err)
	}
	return &result.Project, resp.StatusCode, nil
}

func newRedmineRequest(path string) (*http.Request, error) {
	req, err := http.NewRequest("GET", strings.TrimSuffix(common.Config.Redmine.Url, "/")+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Monokit/devel")
	req.Header.Set("X-Redmine-Api-Key", common.Config.Redmine.Api_key)
	return req, nil
}

// scanClosedProjects pages through every closed project and matches them
// against prefixes of the host identifier.
func scanClosedProjects(client *http.Client) bool {
	limit := 100
	offset := 0

	for {
		req, err := newRedmineRequest(fmt.Sprintf("/projects.json?status=%d&limit=%d&offset=%d", redmineProjectStatusClosed, limit, offset))
		if err != nil {
			log.Error().Err(err).Msg("Failed to create request to get the inactive projects from redmine for host " + common.Config.Identifier + " while uninstalling monokit.")
			return false
		}

		resp, err := client.Do(req)
		if err != nil {
			log.Error().Err(err).Msg("Failed to make request to get the inactive projects from redmine for host " + common.Config.Identifier + " while uninstalling monokit.")
			return false
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			log.Error().Int("statusCode", resp.StatusCode).Str("body", string(body)).Msg("API returned error for host " + common.Config.Identifier + " while uninstalling monokit.")
			return false
		}

		var result RedmineResponse
		if err := json.Unmarshal(body, &result); err != nil {
			log.Error().Err(err).Msg("Failed to parse JSON for host " + common.Config.Identifier + " while uninstalling monokit.")
			return false
		}

		projectMap := make(map[string]bool)
		for _, p := range result.Projects {
			projectMap[p.Identifier] = true
		}

		parts := strings.Split(common.Config.Identifier, "-")
		for i := len(parts); i > 0; i-- {
			candidate := strings.Join(parts[:i], "-")
			if projectMap[candidate] {
				ProjectIdentifier = candidate
				return true
			}
		}

		if len(result.Projects) < limit {
			break
		}
		offset += limit
	}

	return false
}

func notify(message string) {
	common.Alarm(message, "alarm", ProjectIdentifier+"-self-destruct", true)
}

func removeCron() {
	output, err := exec.Command("crontab", "-l").Output()
	if err != nil {
		log.Error().Err(err).Msg("Failed to get crontab")
		notify("Failed to get crontab for host " + common.Config.Identifier + " while uninstalling monokit. Skipping cron removal.")
		return
	}
	var newCrontab []string
	scanner := bufio.NewScanner(strings.NewReader(string(output)))
	for scanner.Scan() {
		line := scanner.Text()

		if strings.HasPrefix(line, "#Ansible:") {
			if scanner.Scan() {
				nextLine := scanner.Text()
				if !strings.Contains(nextLine, "/usr/local/bin/monokit") {
					newCrontab = append(newCrontab, line, nextLine)
				}
				continue
			}
			newCrontab = append(newCrontab, line)
			break
		}
		if !strings.Contains(line, "/usr/local/bin/monokit") {
			newCrontab = append(newCrontab, line)
		}
	}

	if err := scanner.Err(); err != nil {
		log.Error().Err(err).Msg("Error scanning crontab output")
	}

	cmd := exec.Command("crontab", "-")
	cmd.Stdin = strings.NewReader(strings.Join(newCrontab, "\n") + "\n")
	if err := cmd.Run(); err != nil {
		log.Error().Err(err).Msg("Failed to update crontab")
		notify("Failed to update crontab for host " + common.Config.Identifier)
	}
	notify("Successfully removed cron for host " + common.Config.Identifier + " while uninstalling monokit.")
}

func removeFromSSHD() {
	path := "/etc/pam.d/sshd"
	file, err := os.Open(path)
	if err != nil {
		log.Error().Err(err).Msg("Failed to open " + path)
		notify("Failed to open " + path + " for host " + common.Config.Identifier + " while uninstalling monokit.")
		return
	}
	defer file.Close()

	var newLines []string
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.Contains(line, "monokit") {
			newLines = append(newLines, line)
		}
	}

	if err := scanner.Err(); err != nil {
		log.Error().Err(err).Msg("Error scanning " + path)
		notify("Error scanning " + path + " for host " + common.Config.Identifier + " while uninstalling monokit.")
		return
	}

	outFile, err := os.Create(path)
	if err != nil {
		log.Error().Err(err).Msg("Failed to open " + path + " for writing")
		notify("Failed to open " + path + " for writing for host " + common.Config.Identifier + " while uninstalling monokit.")
		return
	}
	defer outFile.Close()

	writer := bufio.NewWriter(outFile)
	for _, line := range newLines {
		if _, err := writer.WriteString(line + "\n"); err != nil {
			log.Error().Err(err).Msg("Failed to write to " + path)
			notify("Failed to write to " + path + " for host " + common.Config.Identifier + " while uninstalling monokit.")
			return
		}
	}
	if err := writer.Flush(); err != nil {
		log.Error().Err(err).Msg("Failed to flush writer for " + path)
		notify("Failed to flush writer for " + path + " for host " + common.Config.Identifier + " while uninstalling monokit.")
		return
	}
	notify("Successfully removed monokit references from " + path + " for host " + common.Config.Identifier + " while uninstalling monokit.")
}

func removeShutdownNotifier() {
	cmd := exec.Command("systemctl", "list-unit-files", "shutdown-notifier.service")
	output, err := cmd.Output()
	if err != nil {
		log.Error().Err(err).Msg("Failed to check if shutdown-notifier service exists")
		notify("Failed to check if shutdown-notifier service exists for host " + common.Config.Identifier + " while uninstalling monokit.")
		return
	}

	if strings.Contains(string(output), "shutdown-notifier.service") {
		cmd = exec.Command("systemctl", "stop", "shutdown-notifier.service")
		if err := cmd.Run(); err != nil {
			log.Error().Err(err).Msg("Failed to stop shutdown-notifier service")
			notify("Failed to stop shutdown-notifier service for host " + common.Config.Identifier + " while uninstalling monokit.")
		}

		cmd = exec.Command("systemctl", "disable", "shutdown-notifier.service")
		if err := cmd.Run(); err != nil {
			log.Error().Err(err).Msg("Failed to disable shutdown-notifier service")
			notify("Failed to disable shutdown-notifier service for host " + common.Config.Identifier + " while uninstalling monokit.")
		}

		path := "/etc/systemd/system/shutdown-notifier.service"
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			log.Error().Err(err).Msg("Failed to remove " + path)
			notify("Failed to remove " + path + " for host " + common.Config.Identifier + " while uninstalling monokit.")
		} else {
			notify("Successfully removed shutdown-notifier service for host " + common.Config.Identifier + " while uninstalling monokit.")
		}

		cmd = exec.Command("systemctl", "daemon-reload")
		if err := cmd.Run(); err != nil {
			log.Error().Err(err).Msg("Failed to reload daemon")
		}
	}
}

func deleteMonokit() {
	xdgStateHome := os.Getenv("XDG_STATE_HOME")
	if xdgStateHome == "" {
		xdgStateHome = os.Getenv("HOME") + "/.local/state"
	}
	paths := []string{
		"/var/lib/monokit",
		"/etc/mono",
		"/etc/mono.sh",
		"/tmp/mono",
		"/tmp/monokit",
		"/tmp/mono.sh",
		"/var/log/monokit",
		"/var/log/monokit.log",
		xdgStateHome + "/monokit",
		"/usr/local/bin/monokit",
	}
	for _, path := range paths {
		exists, err := exists(path)
		if err != nil {
			log.Error().Err(err).Msg("Failed to check if " + path + " exists")
			notify("Failed to check if " + path + " exists for host " + common.Config.Identifier + " while uninstalling monokit.")
			return
		}
		if exists {
			err = os.RemoveAll(path)
			if err != nil {
				log.Error().Err(err).Msg("Failed to remove " + path)
				notify("Failed to remove " + path + " for host " + common.Config.Identifier + " while uninstalling monokit.")
			} else {
				notify("Successfully removed " + path + " for host " + common.Config.Identifier + " while uninstalling monokit.")
			}
		}
	}
}

func exists(path string) (bool, error) {
	_, err := os.Stat(path)
	if err == nil {
		return true, nil
	}
	if os.IsNotExist(err) {
		return false, nil
	}
	return false, err
}
