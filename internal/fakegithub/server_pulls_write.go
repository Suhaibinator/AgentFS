package fakegithub

// Owner: group G2 (pr-write). Register handlers for creating and changing
// pull requests and reviews here, for example
//
//	HandleREST("POST /repos/{owner}/{repo}/pulls", ...)
//	HandleGraphQL("PullRequestReadyForReview", ...)
//
// Mirror GitHub's validation errors (ValidationFailed) so retry handling can
// be tested, such as "A pull request already exists for OWNER:BRANCH.".
