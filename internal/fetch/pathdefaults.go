package fetch

import (
	"fmt"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// The load-time rule of a request.path placeholder's default, for the types
// that bind path parameters: http and graphite in a URL's path, and
// localfile, sshfile and s3file in a file's. grpc has no request.path, so a
// build with only it leaves this out.

// checkPathParams refuses, when the configuration loads, a request.path
// with a malformed placeholder, or one whose default no probe could be sent
// with. Every
// probe that left the parameter out would fail with an error that blames
// the probe. check is the function the request type holds a value to when a
// probe binds it, so a default is refused at load by exactly the rule that
// would refuse it at every probe.
func checkPathParams(x *model.Collector, check func(name, value string) error) error {
	if !HasPathParams(x.Request.Path) {
		return nil
	}
	placeholders, err := parsePathParams(x.Request.Path)
	if err != nil {
		return fmt.Errorf("collector %q: %w", x.Name, err)
	}
	for _, p := range placeholders {
		if !p.HasDefault {
			continue
		}
		if err := check(p.Name, p.Default); err != nil {
			if p.Clock != nil {
				return fmt.Errorf("collector %q request.path: the clock placeholder {{%s}} writes values such as %q, which no probe could use (%w), so every probe would fail; choose another format", x.Name, p.Name, p.Default, err)
			}
			return fmt.Errorf("collector %q request.path: the default of %s is %q, which no probe could use (%w), so every probe that leaves %s out would fail; change the default", x.Name, p.Name, p.Default, err, p.Name)
		}
	}
	return nil
}
