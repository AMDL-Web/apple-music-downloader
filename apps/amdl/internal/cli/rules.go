package cli

import (
	"flag"
	"io"
	"os"
	"strings"

	"amdl/internal/outputrule"
)

const ruleDocumentUsage = "rule JSON text, @path to a JSON file, or - to read stdin"

func readRuleDocument(stdin io.Reader, arg string) (string, error) {
	var src io.Reader
	switch {
	case arg == "-":
		src = stdin
	case strings.HasPrefix(arg, "@"):
		f, err := os.Open(arg[1:])
		if err != nil {
			return "", usageErr("read --document: %v", err)
		}
		defer f.Close()
		src = f
	default:
		src = strings.NewReader(arg)
	}
	const limit = outputrule.MaxDocumentBytes
	raw, err := io.ReadAll(io.LimitReader(src, limit+1))
	if err != nil {
		return "", usageErr("read --document: %v", err)
	}
	if len(raw) > limit {
		return "", usageErr("rule document exceeds %d bytes", limit)
	}
	text := string(raw)
	if strings.TrimSpace(text) == "" {
		return "", usageErr("--document requires rule JSON")
	}
	return text, nil
}

// Validation is local even when --server names an embedded or remote backend.
func checkRuleCmd(fs *flag.FlagSet) func(*env, []string) error {
	arg := fs.String("document", "", ruleDocumentUsage)
	return func(e *env, args []string) error {
		if len(args) > 0 || *arg == "" {
			return usageErr("usage: amdl rules check --document <JSON|@path|->")
		}
		text, err := readRuleDocument(e.Stdin, *arg)
		if err != nil {
			return err
		}
		result, err := outputrule.CheckDocument(text)
		if err != nil {
			return &cliError{Code: "invalid_rule", Message: err.Error(), Hint: "correct the rule JSON and run amdl rules check again", exit: exitInput}
		}
		if err := e.out.result(result); err != nil {
			return err
		}
		if len(result.Results) > 0 && !result.Verified {
			return &cliError{Code: "rule_test_failed", Message: result.ErrorText(), Hint: "inspect results[].differences and correct the rule before saving", exit: exitInternal}
		}
		return nil
	}
}
