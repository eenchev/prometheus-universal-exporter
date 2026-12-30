package config

import (
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/eenchev/prometheus-universal-exporter/internal/hook"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"gopkg.in/yaml.v3"
)

// LoadOption adjusts how a configuration document is read. Options are
// variadic so that reading a file without them — which is what every test and
// every default path does — stays the plain call it was.
type LoadOption func(*loadOptions)

type loadOptions struct {
	expandEnv bool
	// flag is the flag that turned expansion on, named when a reference
	// cannot be expanded.
	flag string
	// namedFilesUnread is WithoutNamedFiles.
	namedFilesUnread bool
	// exporterInstance is WithExporterInstanceName.
	exporterInstance string
}

// Each document has its own expansion flag: --config.expand-env for the
// configuration and its collector files, and --static-targets.expand-env for
// the static target file. The static target file holds the addresses and
// credentials of what is scraped. An operator may want those from the
// environment while the configuration is committed as written, or the other
// way round.
const (
	configEnvFlag        = "--config.expand-env"
	staticTargetsEnvFlag = "--static-targets.expand-env"
)

// WithEnvExpansion substitutes ${NAME} references from the process environment
// before the configuration is parsed. It is what --config.expand-env turns on.
func WithEnvExpansion() LoadOption {
	return func(o *loadOptions) { o.expandEnv, o.flag = true, configEnvFlag }
}

// WithStaticTargetsEnvExpansion does for the static target file what
// WithEnvExpansion does for the configuration. It is what
// --static-targets.expand-env turns on.
func WithStaticTargetsEnvExpansion() LoadOption {
	return func(o *loadOptions) { o.expandEnv, o.flag = true, staticTargetsEnvFlag }
}

// WithoutNamedFiles loads the configuration without opening the files it
// names (namedFiles): the TLS files of otlp.tls, the username and password
// files of web.basic_auth, and a grpc collector's protoset_file and
// proto_files with their imports. Every other check is made. A grpc
// collector whose descriptors come from files is not checked against them,
// and neither are the messages of the static targets that use it. The target
// allocator uses this to check the configuration it serves: those files are
// mounted on the replicas, which check them when they load it, and not on
// the allocator. The configuration and its collector files are read as
// always.
func WithoutNamedFiles() LoadOption {
	return func(o *loadOptions) { o.namedFilesUnread = true }
}

// WithExporterInstanceName sets the value otlp.exporter_instance takes when
// it is left out, in place of the host name. It is the --allocator.member
// name of an exporter in allocator mode, the name the allocator knows the
// replica by. "" means the host name.
func WithExporterInstanceName(name string) LoadOption {
	return func(o *loadOptions) { o.exporterInstance = name }
}

// readDocument reads a configuration file, a collector file or a static
// target file. A file it cannot read is a readError, which the watch tries
// again at every tick (Manager.configUnread).
func readDocument(path string, opts []LoadOption) ([]byte, error) {
	b, _, err := readDocumentSource(path, opts)
	return b, err
}

// readDocumentSource is readDocument, which also gives the file as it is
// written, before its references were expanded (recordWritten).
func readDocumentSource(path string, opts []LoadOption) (document, raw []byte, err error) {
	var options loadOptions
	for _, apply := range opts {
		apply(&options)
	}
	raw, err = readFile.Get()(path)
	if err != nil {
		return nil, nil, &readError{err: err}
	}
	if !options.expandEnv {
		return raw, raw, nil
	}
	document, err = expandEnvironment(path, raw, options.flag)
	return document, raw, err
}

// readFile reads the file at path for readDocument; tests set it to make a
// file unreadable in a way the watch's stamps do not see, which the user
// running the tests may be able to read whatever its permissions.
var readFile = hook.New(os.ReadFile)

// readError is the error for a file readDocument could not read: missing,
// unreadable because of its own or a directory's permissions, or itself a
// directory. Its text is that of the wrapped error. Such a file may become
// readable without its stamp changing (its owner, an ACL or a directory's
// permissions changed). So while a reload is refused for this error, the
// watch reads the file again at every tick. It does not do so for a reload
// refused for what a file says.
type readError struct{ err error }

func (e *readError) Error() string { return e.err.Error() }

func (e *readError) Unwrap() error { return e.err }

// unreadable reports whether err says a file could not be read (readError),
// alone or among other problems.
func unreadable(err error) bool {
	var re *readError
	return errors.As(err, &re)
}

// Load reads the configuration file at path and the collector files it
// lists, and validates the result.
func Load(path string, opts ...LoadOption) (*model.Config, error) {
	return load(path, opts, nil)
}

// load is Load. decoded, when given, is called with the configuration as its
// files write it, once they could be read and before validation. Validation
// opens the files the configuration names (namedFiles), so a reload that
// stamps them stamps them before they are read.
func load(path string, opts []LoadOption, decoded func(*model.Config)) (*model.Config, error) {
	b, raw, err := readDocumentSource(path, opts)
	if err != nil {
		return nil, err
	}
	document := parsedDocument(b)
	if err = refuseNotScalarKeys.Get()(document); err != nil {
		return nil, err
	}
	var c model.Config
	dec := yaml.NewDecoder(strings.NewReader(string(b)))
	dec.KnownFields(true)
	if err = withValueProblems(withoutExtensionKeys(dec.Decode(&c)), document, &c); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("configuration file %s is empty; it must define collectors", path)
		}
		return nil, yamlError(model.YAMLSyntaxError(b, err))
	}
	if err = oneDocument(dec, b); err != nil {
		return nil, err
	}
	// The configuration's defaults are its own collectors', given before
	// the collector files' join them.
	ownDefaultsErr := applyOwnDefaults(&c, document)
	recordWritten(raw, c.Collectors)
	err = model.JoinProblems(ownDefaultsErr, mergeCollectorFiles(&c, path, opts))
	if decoded != nil {
		decoded(&c)
	}
	var options loadOptions
	for _, apply := range opts {
		apply(&options)
	}
	// The collectors that were read are checked even when a collector file
	// could not be read, so one run reports the mistakes of every file. The
	// exception is a file whose defaults were refused: checked without the
	// values they would have taken, its collectors would be refused for what
	// the defaults block was to give them. A collector file's collectors are
	// left out with it (loadCollectorFile), and the configuration's own here.
	if err != nil {
		if ownDefaultsErr != nil {
			c.Collectors = slices.DeleteFunc(c.Collectors, func(x model.Collector) bool { return c.CollectorSources[x.Name] == path })
		}
		if len(c.Collectors) > 0 {
			err = model.JoinProblems(err, validate(&c, options))
		}
		return nil, err
	}
	if err = validate(&c, options); err != nil {
		return nil, err
	}
	return &c, nil
}
