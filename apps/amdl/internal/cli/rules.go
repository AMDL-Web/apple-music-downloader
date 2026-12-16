package cli

import (
	"flag"
	"io"
	"os"
	"strings"

	"amdl/internal/outputrule"
)

const (
	ruleDocumentUsage = "rule JSON text, @path to a JSON file, or - to read stdin"
	ruleBundleUsage   = "rule or bundle JSON text, @path to a JSON file, or - to read stdin"
)

func readRuleDocument(stdin io.Reader, arg string, limit int64) (string, error) {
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
	raw, err := io.ReadAll(io.LimitReader(src, limit+1))
	if err != nil {
		return "", usageErr("read --document: %v", err)
	}
	if int64(len(raw)) > limit {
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
	arg := fs.String("document", "", ruleBundleUsage)
	return func(e *env, args []string) error {
		if len(args) > 0 || *arg == "" {
			return usageErr("usage: amdl rules check --document <JSON|@path|->")
		}
		text, err := readRuleDocument(e.Stdin, *arg, outputrule.MaxBundleBytes)
		if err != nil {
			return err
		}
		result, err := outputrule.CheckText(text)
		if err != nil {
			return &cliError{Code: "invalid_rule", Message: err.Error(), Hint: "correct the rule JSON and run amdl rules check again", exit: exitInput}
		}
		if err := e.out.result(result); err != nil {
			return err
		}
		if message := result.ErrorText(); message != "" {
			return &cliError{Code: "rule_test_failed", Message: message, Hint: "inspect results[].differences and rules[].results[].differences and correct the rule before saving", exit: exitInternal}
		}
		return nil
	}
}

func rulesGuide(e *env, args []string) error {
	if len(args) != 0 {
		return usageErr("usage: amdl rules guide")
	}
	_, err := io.WriteString(e.Stdout, outputrule.Guide())
	return err
}
