package usecase_test

import (
	"os"
	"regexp"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A step that writes only the product database is a transaction step: its
// writes and the record of the step commit together, so a worker stopped
// between the two does not write twice.
//
// @spec components/infrastructure/backend/process/durable-workflows "Worker killed after a database write"
func TestDatabaseOnlySteps_AreTransactions(t *testing.T) {
	t.Parallel()
	steps := map[string][]string{
		"settlement_uc.go":              {`"mark released"`, `"unclaim"`},
		"order_issue_uc.go":             {`"commit"`, `"revert commit"`, `"record capture"`},
		"order_lottery_workflow.go":     {`"revert win"`, `"issue"`},
		"order_resale_workflow.go":      {`"revert win"`},
		"checkout_uc.go":                {`"release"`},
		"dispute_settle.go":             {`fmt.Sprintf\("record the refund %d", read\)`, `"mark the dispute settled"`},
		"dispute_uc.go":                 {`fmt.Sprintf\("cancel listings %d", round\)`, `fmt.Sprintf\("accept %d", round\)`},
		"lottery_draw_workflow.go":      {`"persist outcome"`},
		"resale_draw_workflow.go":       {`"draw"`},
		"concert_discovery_workflow.go": {`"remove"`},
		"user_delete_workflow.go":       {`"remove-user"`, `"forget"`},
		"passkey_workflow.go":           {`fmt.Sprintf\("record-%d", look\)`, `"remove"`},
	}
	for file, names := range steps {
		src, err := os.ReadFile(file)
		require.NoError(t, err)
		for _, name := range names {
			assert.Regexp(t, regexp.MustCompile(`(?:Transaction|disputeTransaction)\(ctx, f, `+name+`,`), string(src),
				"%s: the step %s writes only the database", file, name)
		}
	}
}
