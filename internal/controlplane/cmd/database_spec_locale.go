package cmd

import (
	"context"
	"fmt"

	"github.com/pgEdge/pgedge-cli/internal/controlplane/api"
	"github.com/pgEdge/pgedge-cli/internal/output"
)

// localeMinVersion is the first Control Plane that reads a spec's
// locale. Older servers decode it without DisallowUnknownFields, so
// they drop it and create the database with the default locale, which
// cannot be changed afterwards.
const localeMinVersion = "1.0.0"

// refuseLocaleOnOldServer refuses a spec carrying locale when the
// server reports a version below localeMinVersion. A version it cannot
// read lets the create through: refusing on a dev build would block
// the servers most likely to support it.
func refuseLocaleOnOldServer(
	client *api.ClientWithResponses, c connConfig,
	locale *api.DatabaseLocale,
) error {
	if locale == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), c.timeout)
	defer cancel()
	resp, err := client.GetVersionWithResponse(ctx)
	if err != nil || resp.JSON200 == nil {
		return nil
	}
	got, ok := parseSemverish(resp.JSON200.Version)
	need, needOK := parseSemverish(localeMinVersion)
	if !ok || !needOK || compareSemverish(got, need) >= 0 {
		return nil
	}
	return &ExitError{
		msg: fmt.Sprintf("the spec sets locale, which needs Control "+
			"Plane %s or later; this server reports %s, which would "+
			"ignore it and create the database with its default "+
			"locale. Remove locale from the spec, or upgrade the server.",
			localeMinVersion, output.Sanitize(resp.JSON200.Version)),
		code: ExitUsage,
	}
}
