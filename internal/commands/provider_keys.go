package commands

import (
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"github.com/reposwarm/reposwarm-cli/internal/api"
	"github.com/reposwarm/reposwarm-cli/internal/config"
)

// ANTHROPIC_BASE_URL and ANTHROPIC_API_KEY in the worker belong together: the
// key goes to that URL, or to Anthropic when there is none. A provider command
// does one of four things with the two:
//
//	send  the worker gets our URL and key, and loses the one we do not have
//	keep  the worker keeps both; the saved ones can be sent with the printed command
//	hold  the worker keeps both, and nothing is sent: a key could go to the wrong place
//	ask   nothing changes: the user has to say which URL is meant
//
// Which one it is depends on what the worker has. "Ours" is a value that is
// saved in the CLI config, or that can be by what the API shows of it.
//
//	To Anthropic      | no key | our key | another key
//	no URL            | send   | send    | send a key given now, else keep
//	our proxy's URL   | send   | send    | send a key given now, else hold
//	another URL       | hold   | hold    | hold; with Docker send a new key typed now
//
//	To LiteLLM                 | no key | our key | another key
//	this proxy's URL           | send   | send    | send a key given now, else keep
//	no URL                     | send   | send    | send if there is a proxy key, else hold
//	another URL, URL given now | send   | send    | send if there is a proxy key, else hold
//	another URL, key given now | ask    | ask     | ask
//	another URL, neither given | keep   | keep    | keep
//
// One case more, to LiteLLM: the worker uses the saved proxy key with another URL.
// It can be the key of either, so hold, unless the key is typed now.
//
// 'provider set' gives the saved values. To Anthropic with no key to send: a key
// next to no URL stays when it was Anthropic already; a switch removes one of ours,
// which is the proxy's. LiteLLM with no URL of ours: a key given
// now is for the URL that the worker has; otherwise nothing is sent.
//
// In a Docker install the CLI sees the values and names what leaves worker.env,
// so there it also sends where the table holds back because of another key (to
// LiteLLM), and a change of provider replaces another key and another URL. To
// Anthropic it does not when there is no key to send, or when it is the key that
// the worker uses with that URL. To LiteLLM with no URL of ours the pair stays,
// but a change of provider and 'provider set' take the Anthropic key away.
type keyMove int

const (
	sendOurs keyMove = iota
	keepWorkers
	holdBack
	askURL
)

// owner says whose a value in the worker is.
type owner int

const (
	nobody  owner = iota // the worker has none
	ours                 // saved in the config, or sent now
	another              // set by hand, or by someone else
)

// decide reads the table above. sendsURL and sendsKey say what there is to send.
func (k *keySetup) decide(workerURL, workerKey owner, sendsURL, sendsKey bool) keyMove {
	docker := k.composeDir != ""
	isSwitch := docker && !k.sameAsOld
	mayReplaceKey := workerKey != another || k.keyGiven || (isSwitch && sendsKey)

	if k.provider == config.ProviderAnthropic {
		isTyped := k.keyGiven && !k.fromShell && !k.onlySaved
		switch {
		case workerURL == another && isSwitch && sendsKey && workerKey != ours:
			return sendOurs
		case workerURL == another && !(docker && isTyped):
			return holdBack
		case workerURL == nobody && !sendsKey && k.sameAsOld && !docker:
			return keepWorkers
		case mayReplaceKey:
			return sendOurs
		case workerURL == nobody:
			return keepWorkers
		}
		return holdBack
	}

	switch {
	case !sendsURL && workerURL == nobody && !docker:
		return holdBack
	case !sendsURL && workerURL == another && !k.keyGiven:
		return keepWorkers
	case !sendsURL:
		return sendOurs
	case workerURL == another && !k.urlGiven && isSwitch:
		return sendOurs
	case workerURL == another && !k.urlGiven && k.keyGiven:
		return askURL
	case workerURL == another && !k.urlGiven:
		return keepWorkers
	case mayReplaceKey:
		return sendOurs
	case workerURL == ours:
		return keepWorkers
	case sendsKey || docker:
		return sendOurs
	}
	return holdBack
}

// fitWorker reads what the worker has, decides, and leaves in vars, the values
// to send, only what goes to the worker.
func (k *keySetup) fitWorker(pc *config.ProviderConfig, vars map[string]string, client *api.Client) error {
	if k.provider == config.ProviderBedrock {
		return nil
	}
	var readErr error
	if k.worker, readErr = k.readWorker(client); readErr != nil {
		k.move, k.unchecked = holdBack, true
		k.told = k.sayUnreadable(*pc, vars, readErr)
		delete(vars, "ANTHROPIC_BASE_URL")
		delete(vars, "ANTHROPIC_API_KEY")
		return nil
	}

	shownURL, shownKey := k.worker["ANTHROPIC_BASE_URL"], k.worker["ANTHROPIC_API_KEY"]
	workerURL, workerKey := ownerOfURL(shownURL, pc.ProxyURL), nobody
	onlyInShell := k.fromShell || pc.APIKey == ""
	if k.provider == config.ProviderAnthropic && onlyInShell && workerURL != nobody && isSameKey(shownKey, vars["ANTHROPIC_API_KEY"]) {
		pc.APIKey, k.keyGiven = k.saved.APIKey, false // the worker uses it with the proxy, so it is the proxy's
		delete(vars, "ANTHROPIC_API_KEY")
	}
	if k.provider == config.ProviderAnthropic && k.composeDir != "" && workerURL == another {
		isProxys := isSameKey(shownKey, k.saved.ProxyKey) && k.saved.APIKey != k.saved.ProxyKey
		if isProxys && (!k.sameAsOld || k.saved.ProxyURL == "") {
			workerURL = ours // only the config has a newer one, or none
		} else if isSameKey(shownKey, vars["ANTHROPIC_API_KEY"]) {
			k.keyGiven = false // it is no new key
		}
	}
	if unquoted(shownKey) != "" {
		workerKey = another
	}
	for _, key := range []string{k.saved.APIKey, k.saved.ProxyKey, vars["ANTHROPIC_API_KEY"]} {
		if isSameKey(shownKey, key) {
			workerKey = ours
		}
	}

	isLiteLLM := k.provider == config.ProviderLiteLLM
	k.noURL = isLiteLLM && pc.ProxyURL == "" && workerURL == nobody
	if k.noURL || (isLiteLLM && pc.ProxyURL == "" && !k.keyGiven) {
		delete(vars, "ANTHROPIC_API_KEY") // without its URL it could go anywhere
	}
	_, sendsKey := vars["ANTHROPIC_API_KEY"]
	k.move = k.decide(workerURL, workerKey, pc.ProxyURL != "", sendsKey)
	usedElsewhere := isLiteLLM && sendsKey && workerURL == another && isSameKey(shownKey, pc.ProxyKey) && !isSameKey(shownURL, pc.ProxyURL)
	if usedElsewhere && (!k.keyGiven || k.onlySaved) {
		k.move = holdBack
	}
	isAnthropics := isSameKey(shownKey, k.saved.APIKey) && k.saved.APIKey != k.saved.ProxyKey
	if isLiteLLM && k.composeDir != "" && pc.ProxyURL == "" && k.move == keepWorkers && isAnthropics && (!k.sameAsOld || k.onlySaved) {
		k.move = sendOurs // nothing to send, but that key leaves the proxy
	}
	switch k.move {
	case sendOurs:
		return nil
	case askURL:
		return fmt.Errorf("the worker uses the proxy URL %s, "+notTheSaved(isMasked(shownURL))+", %s: say which one you mean with --proxy-url <url>. Nothing was changed",
			config.RedactURL(unquoted(shownURL)), config.RedactURL(pc.ProxyURL))
	case keepWorkers:
		// A key of ours is not for a URL that is not. One next to no URL can
		// be a proxy's, and the check would show it to Anthropic.
		k.unchecked = !isLiteLLM || workerKey == ours
		k.told = k.sayKept(*pc, workerURL, workerKey, sendsKey)
	case holdBack:
		k.unchecked = true
		k.told = k.sayHeld(*pc, workerURL, workerKey, sendsKey, usedElsewhere)
	}
	delete(vars, "ANTHROPIC_BASE_URL")
	delete(vars, "ANTHROPIC_API_KEY")
	if k.composeDir != "" { // a line of another provider that is not in vars leaves worker.env
		for _, name := range []string{"ANTHROPIC_BASE_URL", "ANTHROPIC_API_KEY"} {
			if line, ok := k.worker[name]; ok {
				vars[name] = line
			}
		}
	}
	return nil
}

func (k *keySetup) readWorker(client *api.Client) (map[string]string, error) {
	switch {
	case k.composeDir != "":
		return readEnvLines(filepath.Join(k.composeDir, "worker.env")), nil
	case client != nil:
		return workerEnvBehindAPI(client)
	}
	return nil, nil // nothing will be sent
}

// isSameKey reports whether shown, the worker's key as the CLI sees it, is or
// can be key. The API shows the quotes of a quoted line too.
func isSameKey(shown, key string) bool {
	return key != "" && (unquoted(shown) == key ||
		slices.Contains([]string{hiddenForm(key), hiddenForm(`"` + key + `"`), hiddenForm("'" + key + "'")}, shown))
}

// ownerOfURL says whose shown, the worker's URL, is. Anthropic's own address
// counts as none. The API hides only a URL with a password.
func ownerOfURL(shown, proxyURL string) owner {
	switch {
	case !config.IsGateway(unquoted(shown)):
		return nobody
	case sameAddress(unquoted(shown), proxyURL), strings.Contains(proxyURL, "@") && isSameKey(shown, proxyURL):
		return ours
	}
	return another
}

func sameAddress(a, b string) bool { return strings.TrimRight(a, "/") == strings.TrimRight(b, "/") }

func notTheSaved(hidden bool) string {
	if hidden {
		return "and the CLI cannot see whether that is the saved one"
	}
	return "which is not the saved one"
}

// saySendCommand prints how to send what is saved. An Anthropic key that only
// the shell has is not saved, so that one has to be given.
func saySendCommand(pc config.ProviderConfig) {
	if pc.Provider == config.ProviderAnthropic && pc.APIKey == "" {
		say("note", "  "+giveAnthropicKeyCommand)
		return
	}
	say("note", "  reposwarm config provider set "+string(pc.Provider))
}

// The three below tell why the worker did not get our URL and key, and how to go
// on. They return false when there was nothing to send, and so nothing to tell.

func (k *keySetup) sayUnreadable(pc config.ProviderConfig, vars map[string]string, readErr error) bool {
	if vars["ANTHROPIC_API_KEY"] == "" && vars["ANTHROPIC_BASE_URL"] == "" {
		return false
	}
	say("warning", fmt.Sprintf("Could not see which URL and key the worker has, so neither was sent: a key could go to the wrong place (%v). When the API works, send them, then restart the worker:", readErr))
	saySendCommand(pc)
	return true
}

func (k *keySetup) sayKept(pc config.ProviderConfig, workerURL, workerKey owner, sendsKey bool) bool {
	key, address := k.worker["ANTHROPIC_API_KEY"], k.worker["ANTHROPIC_BASE_URL"]
	switch {
	case k.provider == config.ProviderLiteLLM && workerURL == another && pc.ProxyURL != "":
		say("note", "The worker keeps its own proxy URL and key, "+notTheSaved(isMasked(address))+". This sends the saved ones:")
	case k.provider == config.ProviderLiteLLM && workerURL == another && k.composeDir != "" && !k.sameAsOld:
		say("note", "The worker keeps its own proxy URL and key: no proxy URL is saved")
		return true
	case sendsKey:
		say("note", "The worker keeps its own ANTHROPIC_API_KEY, "+notTheSaved(isMasked(key))+". This sends the saved one:")
	default:
		return false
	}
	if !sendsKey && workerKey == another {
		say("note", "  "+unsetCommand("ANTHROPIC_API_KEY")) // first: it must not go to the saved URL
	}
	saySendCommand(pc)
	return true
}

func (k *keySetup) sayHeld(pc config.ProviderConfig, workerURL, workerKey owner, sendsKey, usedElsewhere bool) bool {
	switch {
	case usedElsewhere:
		say("warning", "The worker uses the saved proxy key, or one that looks like it, with another URL than the saved one. The CLI cannot tell for which of the two it is, so nothing was sent. Give the URL with its key, then restart the worker:")
		say("note", "  reposwarm config provider setup --non-interactive --provider litellm --proxy-url <url> --proxy-key <key>")
		return true
	case k.provider == config.ProviderAnthropic && !sendsKey && k.composeDir == "":
		return false // sayWhatASwitchLeaves tells
	case k.provider == config.ProviderAnthropic && !sendsKey && workerKey == nobody:
		sayURLFirst()
		return true
	case k.provider == config.ProviderAnthropic && (!sendsKey || (k.composeDir != "" && workerURL == another && workerKey == ours)):
		sayUnknownKeyStays()
		return true
	case k.provider == config.ProviderAnthropic && workerURL == ours:
		say("warning", "The worker has the saved proxy URL with a key that is not a saved one, so nothing was sent. To use Anthropic and lose that key, send yours, then restart the worker:")
	case k.provider == config.ProviderAnthropic:
		say("warning", "The worker has another URL in ANTHROPIC_BASE_URL, so the Anthropic key was not sent: it would go there. If that is your own gateway and it needs another key: reposwarm config worker-env set ANTHROPIC_API_KEY <the gateway's key>. To use Anthropic, remove the URL, send the key, then restart the worker:")
		say("note", "  "+unsetCommand("ANTHROPIC_BASE_URL"))
	case k.noURL:
		return false // say and sayWhatASwitchLeaves tell
	default:
		say("warning", "The worker has an ANTHROPIC_API_KEY that is not known to be for this proxy, so the proxy URL was not sent: that key would go there. If the proxy needs a key, repeat this with --proxy-key <key>. If not, remove the key, send the URL, then restart the worker:")
		say("note", "  "+unsetCommand("ANTHROPIC_API_KEY"))
	}
	saySendCommand(pc)
	return true
}

// sendWorkerVars sends vars to the worker behind the API and returns the errors
// by name.
func (k *keySetup) sendWorkerVars(client *api.Client, vars map[string]string) map[string]error {
	refused := map[string]error{}
	for _, name := range slices.Sorted(maps.Keys(vars)) {
		if name == "ANTHROPIC_BASE_URL" || name == "ANTHROPIC_API_KEY" {
			continue
		}
		if err := putWorkerVar(client, name, vars[name]); err != nil {
			refused[name] = err
		}
	}
	if k.provider == config.ProviderBedrock || k.move != sendOurs {
		if refused["CLAUDE_CODE_USE_BEDROCK"] != nil {
			k.unchecked = true // without it the check uses the key and URL
		}
		return refused // the worker keeps the key and URL that it has
	}
	if name, err := k.sendPair(client, vars["ANTHROPIC_BASE_URL"], vars["ANTHROPIC_API_KEY"]); err != nil {
		refused[name] = err
		k.unchecked = true
	}
	return refused
}

// sendPair makes the worker's URL and key ours; "" is one that we do not have.
// Another key goes before the URL changes, and the new key comes last, so that
// no key ever sits next to a URL that is not its own, also when a request
// fails. It returns the first error and the name it is about.
func (k *keySetup) sendPair(client *api.Client, newURL, newKey string) (name string, err error) {
	const urlName, keyName = "ANTHROPIC_BASE_URL", "ANTHROPIC_API_KEY"
	oldURL, oldKey := k.worker[urlName], k.worker[keyName]
	removesURL := newURL == "" && k.provider == config.ProviderAnthropic && config.IsGateway(unquoted(oldURL))
	changesURL := removesURL || (newURL != "" && !sameAddress(unquoted(oldURL), newURL))
	// "***" is every key of up to eight letters, so it can be another one
	replacesKey := oldKey != "" && (oldKey == "***" || !isSameKey(oldKey, newKey))
	removesKey := replacesKey && (changesURL || newKey == "")

	if removesKey {
		if err := deleteWorkerVar(client, keyName); err != nil {
			return keyName, fmt.Errorf("the old key in the worker could not be removed, so neither URL nor key was changed (%w); before a retry, run: %s", err, unsetCommand(keyName))
		}
		k.sayGone(keyName, oldKey, newKey)
	}
	if removesURL {
		if err := deleteWorkerVar(client, urlName); err != nil {
			return urlName, fmt.Errorf("the proxy URL in the worker could not be removed, so no key was sent (%w)", err)
		}
	}
	if newURL != "" {
		if err := putWorkerVar(client, urlName, newURL); err != nil {
			return urlName, err
		}
	}
	if changesURL && oldURL != "" {
		k.sayGone(urlName, oldURL, newURL)
	}
	if newKey == "" {
		return "", nil
	}
	if err := putWorkerVar(client, keyName, newKey); err != nil {
		return keyName, err
	}
	if replacesKey && !removesKey {
		k.sayGone(keyName, oldKey, newKey)
	}
	return "", nil
}

// sayGone names a value that left the worker.
func (k *keySetup) sayGone(name, old, replacement string) {
	isSaved := isSameKey(old, k.saved.APIKey) || isSameKey(old, k.saved.ProxyKey) || ownerOfURL(old, k.saved.ProxyURL) == ours
	switch {
	case isSameKey(old, replacement):
		say("note", "Set "+name+" in the worker again: the CLI cannot see whether it was the same")
	case isSaved:
		say("note", "The old "+name+" left the worker")
	default:
		say("note", "The old "+name+" left the worker. It is not a saved one, so only you can set it again")
	}
}

func putWorkerVar(client *api.Client, name, value string) error {
	var resp any
	return client.Put(ctx(), "/workers/worker-1/env/"+api.PathSegment(name), map[string]string{"value": value}, &resp)
}

func deleteWorkerVar(client *api.Client, name string) error {
	var resp any
	return client.Delete(ctx(), "/workers/worker-1/env/"+api.PathSegment(name), &resp)
}
