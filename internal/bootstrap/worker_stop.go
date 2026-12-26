package bootstrap

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

// workerStopTime is workerTime in the compose file: docker's own is 10 seconds.
var workerStopTime = fmt.Sprintf("%.0fs", workerTime.Seconds())

// workerStopLines are the lines of the worker service for it.
func workerStopLines(indent string) []string {
	return []string{
		indent + "# A worker that must stop has up to 120 s to end its steps or give them back.",
		indent + "# A step that is cut off can wait 15 minutes before it is tried again.",
		indent + "stop_grace_period: " + workerStopTime,
	}
}

// slowStop is how long docker takes before the person is told why.
var slowStop = 5 * time.Second

// SayWhySlow tells a person who waits for docker to stop the worker what it
// waits for. It says nothing when done is called soon.
func SayWhySlow() (done func()) {
	timer := time.AfterFunc(slowStop, func() {
		sayOnStderr(fmt.Sprintf("Docker is still busy. A worker with work in hand can take up to %.0f minutes to end it or give it back.", workerTime.Minutes()))
	})
	return func() { timer.Stop() }
}

// StopOldWorker stops a worker container that was made without a stop time, so
// that docker does not cut its work off when an upgrade replaces it. startAgain
// is for an upgrade that fails: the old worker would be down.
func StopOldWorker(composeDir string) (startAgain func()) {
	startAgain = func() {}
	out, err := DockerCombined(composeDir, "compose", "ps", "-q", "worker")
	words := strings.Fields(string(out)) // docker can print a warning before the id
	if err != nil || len(words) == 0 {
		return startAgain
	}
	has, err := DockerCombined(composeDir, "inspect", "--format", "{{.Config.StopTimeout}}", words[len(words)-1])
	if err != nil {
		return startAgain
	}
	if _, err := strconv.Atoi(strings.TrimSpace(string(has))); err == nil {
		return startAgain
	}
	_, _ = DockerCombined(composeDir, "compose", "stop", "-t", strings.TrimSuffix(workerStopTime, "s"), "worker")
	return func() { _, _ = DockerCombined(composeDir, "compose", "start", "worker") }
}

// planWorkerStopTime adds the stop time. One that the user wrote stays.
func (p *patcher) planWorkerStopTime(worker *yaml.Node, rep *SecureReport) {
	key := p.workerKeyLine(worker)
	if mapKey(worker, "stop_grace_period") != nil {
		return
	}
	if key < 0 {
		rep.Warnings = append(rep.Warnings, "docker ends the worker 10 seconds after a stop, and the line that gives it more could not be added. Add it to the worker in docker-compose.yml: stop_grace_period: "+workerStopTime)
		return
	}
	indent := strings.Repeat(" ", worker.Content[0].Column-1)
	p.inserts[key] = append(p.inserts[key], workerStopLines(indent)...)
	rep.Notes = append(rep.Notes, "The worker now gets up to "+workerStopTime+" to end its work when it is stopped (docker's own limit is 10s).")
}

// withoutAddedStopTime drops the stop time that the upgrade added.
func withoutAddedStopTime(before, after map[string]any) map[string]any {
	if _, had := before["stop_grace_period"]; !had && after["stop_grace_period"] == workerStopTime {
		delete(after, "stop_grace_period")
	}
	return after
}
