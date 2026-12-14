package venom

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/gosimple/slug"
	"github.com/ovh/venom/interpolate"
	"github.com/ovh/venom/reporting"
)

type dumpFile struct {
	Variables H           `json:"variables"`
	TestStep  TestStep    `json:"step"`
	Result    interface{} `json:"result"`
}

// RunTestStep executes a venom testcase is a venom context
func (v *Venom) RunTestStep(ctx context.Context, e ExecutorRunner, tc *TestCase, tsResult *TestStepResult, stepNumber int, rangedIndex int, step TestStep) {
	ctx = context.WithValue(ctx, ContextKey("executor"), e.Name())

	// Add metrics collector to context if available
	if v.metricsCollector != nil {
		ctx = context.WithValue(ctx, reporting.MetricsCollectorContextKey, v.metricsCollector)
	}

	var assertRes AssertionsApplied
	var result interface{}

	for tsResult.Retries = 0; tsResult.Retries <= e.Retry() && !assertRes.OK; tsResult.Retries++ {
		if tsResult.Retries >= 1 && !assertRes.OK {
			Debug(ctx, "Sleep %d, it's %d attempt", e.Delay(), tsResult.Retries)
			time.Sleep(time.Duration(e.Delay()) * time.Second)
		}

		var err error
		result, err = v.runTestStepExecutor(ctx, e, tc, tsResult, step)
		if err != nil {
			// we save the failure only if it's the last attempt
			if tsResult.Retries == e.Retry() {
				failure := newFailure(ctx, *tc, stepNumber, rangedIndex, -1, "", err)
				tsResult.appendFailure(*failure)
			}
			continue
		}

		Debug(ctx, "result of executor: %s", result)
		mapResult := GetExecutorResult(result)
		mapResultString, _ := DumpString(result)

		if v.Verbose >= 2 {
			fdump := dumpFile{
				Result:    result,
				TestStep:  step,
				Variables: AllVarsFromCtx(ctx),
			}
			output, err := json.MarshalIndent(fdump, "", " ")
			if err != nil {
				Error(ctx, "unable to marshal result: %v", err)
			}

			filename := filepath.Join(v.OutputDir, dumpFilename(StringVarFromCtx(ctx, "venom.testsuite.shortName"), tc.Name, tc.number, stepNumber, rangedIndex))

			// The dump is a debug artifact: failing to write it must not abort the step,
			// otherwise the step's computed variables are never stored.
			if err := os.WriteFile(filename, []byte(HideSensitive(ctx, string(output))), 0o644); err != nil {
				Error(ctx, "Error while creating file %s: %v", filename, err)
			} else {
				tc.computedVerbose = append(tc.computedVerbose, fmt.Sprintf("writing %s", filename))
			}
		}

		for _, i := range e.Info() {
			info, err := interpolate.Do(i, mapResultString)
			if err != nil {
				Error(ctx, "unable to parse %q: %v", i, err)
				continue
			}
			if info == "" {
				continue
			}
			filepath := StringVarFromCtx(ctx, "venom.testsuite.filepath")
			lineNumber := tc.findSourceLine(stepNumber, -1)
			if lineNumber > 0 {
				info += fmt.Sprintf(" (%s:%d)", filepath, lineNumber)
			}
			Info(ctx, info, nil)
			tsResult.ComputedInfo = append(tsResult.ComputedInfo, info)
		}

		if result == nil {
			Debug(ctx, "empty testcase, applying assertions on variables: %v", AllVarsFromCtx(ctx))
			assertRes = applyAssertions(ctx, AllVarsFromCtx(ctx), *tc, stepNumber, rangedIndex, step, nil)
		} else {
			if h, ok := e.(executorWithDefaultAssertions); ok {
				assertRes = applyAssertions(ctx, result, *tc, stepNumber, rangedIndex, step, h.GetDefaultAssertions())
			} else {
				assertRes = applyAssertions(ctx, result, *tc, stepNumber, rangedIndex, step, nil)
			}
		}

		tsResult.AssertionsApplied = assertRes
		tsResult.ComputedVars.AddAll(H(mapResult))

		// Record test check results if metrics collector is enabled
		if v.metricsCollector != nil {
			// Record overall test step result
			stepName := fmt.Sprintf("step_%d", stepNumber)
			if rangedIndex > 0 {
				stepName = fmt.Sprintf("step_%d_%d", stepNumber, rangedIndex)
			}
			v.metricsCollector.RecordTestCheck(stepName, assertRes.OK)
		}
		if assertRes.OK {
			break
		}
		failures, err := testConditionalStatement(ctx, tc, e.RetryIf(), tsResult.ComputedVars, "")
		if err != nil {
			tsResult.appendError(fmt.Errorf("Error while evaluating retry condition: %v", err))
			break
		}
		if len(failures) > 0 {
			failure := newFailure(ctx, *tc, stepNumber, rangedIndex, -1, "", fmt.Errorf("retry conditions not fulfilled, skipping %d remaining retries", e.Retry()-tsResult.Retries))
			tsResult.Errors = append(tsResult.Errors, *failure)
			break
		}
	}

	if tsResult.Retries > 1 && len(assertRes.errors) > 0 {
		tsResult.appendFailure(Failure{Value: fmt.Sprintf("It's a failure after %d attempts", tsResult.Retries)})
	}

	if len(assertRes.errors) > 0 {
		tsResult.appendFailure(assertRes.errors...)
	}

	tsResult.Systemerr += assertRes.systemerr + "\n"
	tsResult.Systemout += assertRes.systemout + "\n"
}

func (v *Venom) runTestStepExecutor(ctx context.Context, e ExecutorRunner, tc *TestCase, ts *TestStepResult, step TestStep) (interface{}, error) {
	ctx = context.WithValue(ctx, ContextKey("executor"), e.Name())

	if e.Timeout() == 0 {
		if e.Type() == "user" {
			return v.RunUserExecutor(ctx, e, tc, ts, step)
		}
		return e.Run(ctx, step)
	}

	ctxTimeout, cancel := context.WithTimeout(ctx, time.Duration(e.Timeout())*time.Second)
	defer cancel()

	ch := make(chan interface{})
	cherr := make(chan error)
	go func(e ExecutorRunner, step TestStep) {
		var err error
		var result interface{}
		if e.Type() == "user" {
			result, err = v.RunUserExecutor(ctx, e, tc, ts, step)
		} else {
			result, err = e.Run(ctx, step)
		}
		if err != nil {
			cherr <- err
		} else {
			ch <- result
		}
	}(e, step)

	select {
	case err := <-cherr:
		return nil, err
	case result := <-ch:
		return result, nil
	case <-ctxTimeout.Done():
		return nil, fmt.Errorf("Timeout after %d second(s)", e.Timeout())
	}
}

// maxFilenameLength is the common filesystem limit (bytes) for a single path component.
const maxFilenameLength = 255

// dumpFilename builds the step dump filename, truncating the slugified suite and
// testcase names so the result never exceeds maxFilenameLength. Uniqueness is kept
// by the testcase, step and range numbers in the suffix.
func dumpFilename(suiteName, testCaseName string, testCaseNumber, stepNumber, rangedIndex int) string {
	suffix := fmt.Sprintf(".testcase.%d.step.%d.%d.dump.json", testCaseNumber, stepNumber, rangedIndex)
	prefix := slug.Make(suiteName) + "." + slug.Make(testCaseName)
	if budget := maxFilenameLength - len(suffix); len(prefix) > budget {
		prefix = prefix[:budget]
	}
	return prefix + suffix
}
