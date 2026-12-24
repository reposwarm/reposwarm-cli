package commands

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/reposwarm/reposwarm-cli/internal/api"
	"github.com/reposwarm/reposwarm-cli/internal/bootstrap"
	"github.com/reposwarm/reposwarm-cli/internal/config"
)

// bedrockCredentialKeys are the worker env keys each Bedrock auth method uses.
// iam-role uses none.
var bedrockCredentialKeys = map[config.BedrockAuthMethod][]string{
	config.BedrockAuthAccessKeys: {"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN"},
	config.BedrockAuthProfile:    {"AWS_PROFILE", "AWS_DEFAULT_PROFILE"},
	config.BedrockAuthSSO:        {"AWS_PROFILE", "AWS_DEFAULT_PROFILE"},
	config.BedrockAuthAPIKeys:    {"AWS_BEARER_TOKEN_BEDROCK"},
}

// credentialsOfOtherMethods returns the credential keys method does not use.
func credentialsOfOtherMethods(method config.BedrockAuthMethod) []string {
	var keys []string
	for _, methodKeys := range bedrockCredentialKeys {
		for _, key := range methodKeys {
			if !slices.Contains(bedrockCredentialKeys[method], key) && !slices.Contains(keys, key) {
				keys = append(keys, key)
			}
		}
	}
	slices.Sort(keys)
	return keys
}

// credentialChange is what a provider command does to the worker's AWS credentials.
// The AWS SDK uses whatever credential it finds, not the one of the saved
// method, so the old ones must go. But a credential that works goes only when
// the user named a method, or gave a credential, and the new one is there.
type credentialChange struct {
	saved        config.BedrockAuthMethod // the method in the config before
	chosen       config.BedrockAuthMethod // the one the user named now, "" for none
	given        map[string]string        // the credentials the user gave now
	savedProfile string                   // the AWS profile in the config before
	// needsAWS says that something else needs the AWS credentials: CodeCommit.
	needsAWS bool

	composeDir string      // "" without Docker: the worker env is behind the API
	client     *api.Client // nil when there is none
	before     map[string]string
	beforeErr  error // why before is not known
}

// readBefore looks at the worker env. Call it before the new values are written.
func (c *credentialChange) readBefore(composeDir string, client *api.Client, clientErr error) {
	c.composeDir, c.client = composeDir, client
	switch {
	case composeDir != "":
		c.before = readEnvLines(filepath.Join(composeDir, "worker.env"))
	case clientErr != nil:
		c.beforeErr = clientErr
	default:
		c.before, c.beforeErr = workerEnvBehindAPI(client)
	}
	for key, value := range c.before {
		c.before[key] = strings.Trim(value, `"'`)
	}
}

// keepProfile leaves the worker's own AWS_PROFILE as it is when the user named
// none now, and saves its name in pc: the next command writes the saved one.
// vars are the values to send. Call it after readBefore.
func (c *credentialChange) keepProfile(pc *config.ProviderConfig, vars map[string]string) {
	usesProfile := pc.BedrockAuth == config.BedrockAuthProfile || pc.BedrockAuth == config.BedrockAuthSSO
	inWorker := c.before["AWS_PROFILE"]
	if !usesProfile || c.given["AWS_PROFILE"] != "" || (inWorker == "" && c.beforeErr == nil) {
		return // the name in pc is the one to send
	}
	delete(vars, "AWS_PROFILE")
	const another = "reposwarm config worker-env set AWS_PROFILE <name>"
	switch {
	case c.beforeErr != nil:
		pc.AWSProfile = c.savedProfile
		say("note", "Could not see whether the worker has an AWS_PROFILE, so none was sent. To set one: "+another)
	case (c.composeDir == "" && isMasked(inWorker)) || strings.ContainsAny(inWorker, "\"'#"): // a comment behind the name
		pc.AWSProfile = c.savedProfile
		say("note", "The worker keeps its AWS_PROFILE, but the CLI cannot read the name. For another: "+another)
	default:
		if pc.AWSProfile != inWorker {
			instead := ""
			if pc.AWSProfile != "" {
				instead = ", not " + pc.AWSProfile
			}
			say("note", fmt.Sprintf("The worker keeps AWS_PROFILE=%s%s. For another: %s", inWorker, instead, another))
		}
		pc.AWSProfile = inWorker
	}
}

// changesMethod reports whether the user asked for another credential.
func (c *credentialChange) changesMethod() bool {
	saved := c.saved
	if parsed, err := config.ParseBedrockAuth(string(saved)); err == nil {
		saved = parsed
	}
	return c.chosen != "" && (c.chosen != saved || len(c.given) > 0)
}

// newPair reports whether the user gave another key pair than the one before.
func (c *credentialChange) newPair() bool {
	for _, key := range []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY"} {
		// Behind the API the old value is masked, so any pair counts as new.
		if value, ok := c.given[key]; ok && (value != c.before[key] || c.composeDir == "") {
			return true
		}
	}
	return false
}

func (c *credentialChange) has(key string) bool { return c.given[key] != "" || c.before[key] != "" }

// missing returns the keys that method needs and the worker does not have.
func (c *credentialChange) missing(method config.BedrockAuthMethod) (keys []string) {
	switch method {
	case config.BedrockAuthAccessKeys:
		keys = []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY"}
	case config.BedrockAuthProfile, config.BedrockAuthSSO:
		if c.savedProfile == "" && !c.has("AWS_DEFAULT_PROFILE") {
			keys = []string{"AWS_PROFILE"}
		}
	case config.BedrockAuthAPIKeys:
		keys = []string{"AWS_BEARER_TOKEN_BEDROCK"}
	}
	return slices.DeleteFunc(keys, func(key string) bool {
		if len(c.given) > 0 && method == config.BedrockAuthAccessKeys {
			return c.given[key] != "" // one half of a new pair does not fit the old other half
		}
		return c.has(key)
	})
}

// finish removes the old credentials once the new values are written, or says
// why they stay. method is the one in the config now; writeErr says that a new
// value was not written. It returns the keys that could not be removed.
func (c *credentialChange) finish(method config.BedrockAuthMethod, writeErr error) (left []string) {
	if c.beforeErr != nil {
		if c.changesMethod() || c.newPair() {
			say("warning", fmt.Sprintf("Could not look for old AWS credentials in the worker env, so none was removed: %v. When the API works, see what is there: reposwarm config worker-env list", c.beforeErr))
			say("note", "Remove an old one: "+unsetCommand("<KEY>"))
		}
		return nil
	}

	if parsed, err := config.ParseBedrockAuth(string(method)); err == nil {
		method = parsed // an old config can hold "long-term-keys"
	}
	var others []string
	for _, key := range credentialsOfOtherMethods(method) {
		if c.before[key] != "" {
			others = append(others, key)
		}
	}
	missing := c.missing(method)

	if c.noAWSFolder(method) {
		say("warning", "The worker does not see ~/.aws, so it cannot use a profile. If this machine has ~/.aws and mountAwsDir is not off, this mounts it: reposwarm upgrade all")
	}
	var drop []string
	switch {
	case (c.chosen == "" && len(c.given) == 0) || (len(missing) == 0 && !c.changesMethod()):
		sayStillThere(others, fmt.Sprintf("The auth method is %s, but the worker env also holds %s, and the worker can use that instead", orDefault(string(method), "iam-role"), strings.Join(others, ", ")))
	case len(missing) > 0:
		say("warning", fmt.Sprintf("The auth method %s needs %s, and none was given. Set it, then restart the worker:", method, strings.Join(missing, " and ")))
		for _, key := range missing {
			say("note", "  reposwarm config worker-env set "+key+" <value>")
		}
		if c.newPair() && c.before["AWS_SESSION_TOKEN"] != "" {
			say("note", "The old AWS_SESSION_TOKEN does not fit the new pair. Remove it, or set the new pair's own:")
			say("note", "  "+unsetCommand("AWS_SESSION_TOKEN"))
		}
		sayStillThere(others, "The old AWS credentials stay until then: "+strings.Join(others, ", "))
	case writeErr != nil:
		sayStillThere(others, "The new values were not all written, so the old AWS credentials stay: "+strings.Join(others, ", "))
	case method == config.BedrockAuthAPIKeys && (c.composeDir == "" || c.needsAWS || c.codeCommitOn()):
		// With Docker DynamoDB is a local container that takes any key
		sayStillThere(others, "DynamoDB and CodeCommit cannot use a Bedrock API key, so the other AWS credentials stay: "+strings.Join(others, ", "))
	case c.noAWSFolder(method):
		sayStillThere(others, "The old AWS credentials stay until the profile works: "+strings.Join(others, ", "))
	default:
		drop = others
		// The AWS SDK prefers AWS_DEFAULT_PROFILE to the AWS_PROFILE given now.
		if c.given["AWS_PROFILE"] != "" && c.before["AWS_DEFAULT_PROFILE"] != "" {
			drop = append(drop, "AWS_DEFAULT_PROFILE")
		}
	}
	// A session token is only valid with the key pair it came with.
	if c.newPair() && len(missing) == 0 && writeErr == nil && c.before["AWS_SESSION_TOKEN"] != "" {
		drop = append(drop, "AWS_SESSION_TOKEN")
	}
	return c.remove(drop)
}

// codeCommitOn reads the worker's own switch. Behind the API its value is
// masked, so there only a switch that is not set counts as off.
func (c *credentialChange) codeCommitOn() bool {
	on := c.before["CODECOMMIT_ENABLED"]
	return on != "" && !strings.EqualFold(on, "false")
}

// sayStillThere warns about credentials that stay and gives the commands that
// remove them. It says nothing when there are none.
func sayStillThere(keys []string, why string) {
	if len(keys) == 0 {
		return
	}
	say("warning", why+". To remove what you do not need, then restart the worker:")
	for _, key := range keys {
		say("note", "  "+unsetCommand(key))
	}
}

func (c *credentialChange) remove(keys []string) (left []string) {
	if len(keys) == 0 {
		return nil
	}
	var removed []string
	if c.composeDir != "" {
		path := filepath.Join(c.composeDir, "worker.env")
		env := readEnvLines(path)
		for _, key := range keys {
			delete(env, key)
		}
		if err := writeWorkerEnvMap(path, env); err != nil {
			left = keys
		} else {
			removed = keys
		}
	} else {
		for _, key := range keys {
			var resp any
			if err := c.client.Delete(ctx(), "/workers/worker-1/env/"+api.PathSegment(key), &resp); err != nil {
				left = append(left, key)
			} else {
				removed = append(removed, key)
			}
		}
	}
	if len(removed) > 0 {
		say("note", "Removed the old AWS credentials from the worker env: "+strings.Join(removed, ", ")+". The CLI keeps no copy of an AWS key or token")
	}
	sayStillThere(left, "Old AWS credentials could not be removed, so the worker may still use them: "+strings.Join(left, ", "))
	return left
}

// noAWSFolder reports whether method needs a profile that a Docker worker cannot
// read.
func (c *credentialChange) noAWSFolder(method config.BedrockAuthMethod) bool {
	if c.composeDir == "" || (method != config.BedrockAuthProfile && method != config.BedrockAuthSSO) {
		return false
	}
	compose, err := os.ReadFile(filepath.Join(c.composeDir, "docker-compose.yml"))
	return err == nil && !strings.Contains(string(compose), bootstrap.AWSContainerDir)
}

func unsetCommand(key string) string {
	return "reposwarm config worker-env unset " + key
}
