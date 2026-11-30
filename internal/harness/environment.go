package harness

import (
	"os"
	"strings"
)

// Environment is the host environment harness workers and model discovery
// inherit. The daemon passes its parsed configuration; a zero value inherits
// the current process environment with no overrides.
type Environment struct {
	// Variables is the environment in os.Environ form. Nil inherits the
	// process environment at each launch.
	Variables []string
	// RuntimeDir replaces the embedded runtime with a staged directory
	// (DIETER_HARNESS_RUNTIME_DIR).
	RuntimeDir string
	// PassThrough names additional variables forwarded to harness workers
	// (DIETER_HARNESS_ENV).
	PassThrough []string
	// RuntimeArchive pins a prebuilt runtime archive. The zero value uses the
	// archive this release binary was built with (ReleaseRuntimeArchive);
	// source builds have none and install with npm.
	RuntimeArchive RuntimeArchive
	// CodexModelHomes lists Codex homes whose models_cache.json may describe
	// the models Codex offers: Dieter's shared Codex home and the provider
	// accounts' auth homes. Discovery reads the newest cache among them, then
	// the host's CODEX_HOME.
	CodexModelHomes func() []string
	// AccountModels lists the native models of each provider account signed
	// in on this machine (the accounts engine's ModelLists). The catalog
	// publishes them per harness and accepts their models. Catalog's
	// SetAccountModels binds it after construction.
	AccountModels func() []AccountModels
	// OMPProviderBaseURLs points Oh My Pi's subscription providers
	// ("anthropic", "openai-codex") at other endpoints in its managed
	// models.yml. Tests only: production turns reach the providers.
	OMPProviderBaseURLs map[string]string
}

// runtimeArchive is the prebuilt runtime this environment installs, if any.
func (e Environment) runtimeArchive() RuntimeArchive {
	if e.RuntimeArchive.SHA256 != "" {
		return e.RuntimeArchive
	}
	return ReleaseRuntimeArchive()
}

func (e Environment) environ() []string {
	if e.Variables != nil {
		return append([]string(nil), e.Variables...)
	}
	return os.Environ()
}

// Value returns one variable of the environment, or "" when it is unset.
func (e Environment) Value(key string) string {
	prefix := key + "="
	value := ""
	for _, item := range e.environ() {
		if strings.HasPrefix(item, prefix) {
			value = strings.TrimPrefix(item, prefix)
		}
	}
	return value
}
