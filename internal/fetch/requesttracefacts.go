package fetch

import "context"

// The request types that tell facts of their requests for their spans
// (TracedRequest.Facts) record them with TraceFacts; a build of none of
// them has no use for it.

// TraceFacts adds facts to those of the last request recorded
// (TracedRequest.Facts). A debug run keeps them too, for the spans its
// Collectors page shows.
func TraceFacts(ctx context.Context, facts ...TraceFact) {
	onLastRequest(ctx, func(r *TracedRequest) { r.Facts = append(r.Facts, facts...) })
}
