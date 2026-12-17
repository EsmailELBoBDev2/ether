package perfharness

import (
	"net/http"
	"strings"
)

func (request sweepRequest) variantName() string {
	if request.variant {
		return request.client.Name
	}
	return ""
}

func (request sweepRequest) registration(result Result) MatrixRouteKey {
	if !request.variant {
		return request.key
	}
	method, pattern, _ := strings.Cut(result.Route, " ")
	return MatrixRouteKey{request.key.Surface, method, pattern}
}

func sweepSkip(skips map[MatrixRouteKey]string, key, registered MatrixRouteKey) string {
	for _, candidate := range []MatrixRouteKey{
		registered, key, {key.Surface, "*", registered.Pattern},
	} {
		if reason := skips[candidate]; reason != "" {
			return reason
		}
	}
	if key.Method == http.MethodHead {
		return skips[MatrixRouteKey{key.Surface, http.MethodGet, registered.Pattern}]
	}
	return ""
}

func (r *Runner) sweepClientRequests(client Client, s *session, skips map[MatrixRouteKey]string) []sweepRequest {
	var requests []sweepRequest
	mount := client.SharedPrefix + client.Prefix
	for _, step := range client.Steps {
		// Cold and warm are supplied by the sweep itself.
		if step.ColdHome {
			continue
		}
		method := sweepMethod(step)
		key := MatrixRouteKey{client.Surface, method, mount + step.Path}
		relative, _, _ := expand(step.Path, s.vars)
		path, _, _ := strings.Cut(mount+relative, "?")
		regMethod, pattern, matched := strings.Cut(r.matrixRoute(client.Surface, method, path), " ")
		reason := sweepSkip(skips, key, MatrixRouteKey{client.Surface, regMethod, pattern})
		if reason == "" && matched {
			reason = sweepSkip(skips, MatrixRouteKey{client.Surface, method, pattern}, MatrixRouteKey{client.Surface, regMethod, pattern})
		}
		if reason == "" {
			reason = skips[key]
		}
		step.Discover = nil
		requests = append(requests, sweepRequest{key: key, client: client, step: step, skip: reason, variant: true})
	}
	return requests
}
