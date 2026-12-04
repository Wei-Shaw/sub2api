package service

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"time"

	lmfpd "github.com/Ikaleio/lm-detector/sdk/go"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	"github.com/gin-gonic/gin"
)

const (
	AccountTestModeFingerprint         = "fingerprint"
	accountTestFingerprintSampleKey    = "account_test_fingerprint_sample"
	accountFingerprintMaxResponseBytes = 1 << 20
)

var errInvalidFingerprintChallenge = errors.New("invalid model fingerprint challenge; select the test mode again to generate a new prompt")

type accountFingerprintSample struct {
	streamedText strings.Builder
	finalText    string
}

func accountFingerprintSampleFromContext(c *gin.Context) *accountFingerprintSample {
	value, _ := c.Get(accountTestFingerprintSampleKey)
	sample, _ := value.(*accountFingerprintSample)
	return sample
}

type AccountFingerprintChallenges struct {
	Prompts []string `json:"prompts"`
	Token   string   `json:"challenge_token"`
}

// GenerateFingerprintChallenges provides an editable prompt and signs the number
// of outputs the SDK expects from the prompt.
func (s *AccountTestService) GenerateFingerprintChallenges() (*AccountFingerprintChallenges, error) {
	if s.cfg == nil || s.cfg.JWT.Secret == "" {
		return nil, errors.New("model fingerprint challenges are unavailable")
	}
	challenges, err := lmfpd.GenerateChallenges(1)
	if err != nil {
		return nil, err
	}
	challenge := challenges[0]
	count := strconv.Itoa(challenge.ExpectedCount)
	return &AccountFingerprintChallenges{
		Prompts: []string{challenge.Prompt},
		Token:   count + "." + base64.RawURLEncoding.EncodeToString(s.fingerprintChallengeMAC(count)),
	}, nil
}

func (s *AccountTestService) fingerprintChallengeMAC(count string) []byte {
	mac := hmac.New(sha256.New, []byte(s.cfg.JWT.Secret))
	mac.Write([]byte("sub2api:account-model-fingerprint:v1\x00" + count))
	return mac.Sum(nil)
}

func (s *AccountTestService) fingerprintExpectedCount(token string) (int, error) {
	if s.cfg == nil || s.cfg.JWT.Secret == "" || len(token) > 128 {
		return 0, errInvalidFingerprintChallenge
	}
	count, encodedMAC, _ := strings.Cut(token, ".")
	mac, err := base64.RawURLEncoding.DecodeString(encodedMAC)
	if err != nil || !hmac.Equal(mac, s.fingerprintChallengeMAC(count)) {
		return 0, errInvalidFingerprintChallenge
	}
	return strconv.Atoi(count)
}

func (s *AccountTestService) testAccountFingerprint(c *gin.Context, account *Account, modelID, prompt, token string) error {
	startedAt := time.Now()
	if !supportsAccountFingerprintProbe(account) {
		return s.sendErrorAndEnd(c, errFingerprintProbeAccount.Message)
	}
	if modelID == "" {
		modelID = openai.DefaultTestModel
	}
	count, err := s.fingerprintExpectedCount(token)
	if err != nil {
		return s.sendErrorAndEnd(c, err.Error())
	}
	if strings.TrimSpace(prompt) == "" {
		return s.sendErrorAndEnd(c, "Model fingerprint detection requires a test prompt")
	}
	repo, err := s.fingerprintProbeRepository()
	if err != nil {
		return s.sendErrorAndEnd(c, err.Error())
	}
	requestModel := accountFingerprintRequestModel(account, modelID)
	ranking, err := s.detectAccountFingerprint(c, account, requestModel, lmfpd.Challenge{Prompt: prompt, ExpectedCount: count})
	if err != nil {
		return s.sendErrorAndEnd(c, err.Error())
	}
	result := newAccountFingerprintProbeResult(accountFingerprintActualUpstreamModel(account, requestModel), ranking, startedAt)
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(c.Request.Context()), 5*time.Second)
	defer cancel()
	if err := repo.SaveAccountFingerprintProbeResult(saveCtx, account, nil, &result); err != nil {
		logAccountTestError(c, err.Error())
		return s.sendErrorAndEnd(c, "Could not save the fingerprint test result")
	}
	s.sendEvent(c, TestEvent{Type: "fingerprint_result", Model: result.DetectedModel})
	s.sendEvent(c, TestEvent{Type: "test_complete", Success: true})
	return nil
}

// When the combined label is only a probe setting, send a real model ID.
// Explicit account mappings for the label still take precedence.
func accountFingerprintRequestModel(account *Account, requested string) string {
	if requested == fingerprintAstraSol {
		if _, mapped := account.ResolveMappedModel(requested); !mapped {
			return fingerprintAstraModel
		}
	}
	return requested
}

func accountFingerprintActualUpstreamModel(account *Account, requestModel string) string {
	model := account.GetMappedModel(requestModel)
	if account.IsOAuth() {
		model = normalizeOpenAIModelForUpstream(account, model)
	}
	return model
}

func (s *AccountTestService) detectAccountFingerprint(c *gin.Context, account *Account, modelID string, challenge lmfpd.Challenge) ([]lmfpd.AnalysisResult, error) {
	if isOpenAIImageModel(account.GetMappedModel(modelID)) {
		return nil, errors.New("model fingerprint detection requires a text model")
	}

	ctx := c.Request.Context()
	loadCtx, cancelLoad := context.WithTimeout(ctx, 30*time.Second)
	detector, err := lmfpd.Load(loadCtx, lmfpd.LoadOptions{})
	cancelLoad()
	if err != nil {
		return nil, fmt.Errorf("could not load the fingerprint reference library: %w", err)
	}

	output, err := s.collectAccountFingerprintSample(c, account, modelID, challenge)
	if err != nil {
		return nil, err
	}
	analysis, err := detector.Analyze([]lmfpd.Output{output}, false)
	if err != nil {
		return nil, fmt.Errorf("could not score model fingerprints: %w", err)
	}
	if len(analysis.Results) == 0 {
		if analysis.UsedOutputs == 0 {
			return nil, errors.New("the fingerprint reply contained too few valid numbers")
		}
		message := "the fingerprint sample did not produce a model ranking"
		if analysis.Evidence.Reason != "" {
			message += ": " + analysis.Evidence.Reason
		}
		return nil, errors.New(message)
	}
	return analysis.Results, nil
}

func newAccountFingerprintProbeResult(requested string, ranking []lmfpd.AnalysisResult, startedAt time.Time) AccountFingerprintProbeResult {
	result := AccountFingerprintProbeResult{
		RequestedModel: requested,
		Status:         AccountFingerprintProbeResultError,
		StartedAt:      startedAt,
		CreatedAt:      time.Now(),
	}
	if len(ranking) == 0 {
		return result
	}
	result.DetectedModel = ranking[0].Model
	expected := accountFingerprintModelIdentity(requested)
	if accountFingerprintModelIdentity(result.DetectedModel) == expected {
		result.Status = AccountFingerprintProbeResultPassed
	} else if slices.ContainsFunc(ranking[1:], func(candidate lmfpd.AnalysisResult) bool {
		return accountFingerprintModelIdentity(candidate.Model) == expected
	}) {
		result.Status = AccountFingerprintProbeResultDegraded
	} else {
		result.Status = AccountFingerprintProbeResultUnclassified
	}
	return result
}

func (s *AccountTestService) runScheduledFingerprintProbe(ctx context.Context, repo AccountFingerprintProbeRepository, claim AccountFingerprintProbeClaim) error {
	startedAt := time.Now()
	modelID := claim.Config.Model
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = (&http.Request{}).WithContext(ctx)
	c.Set(accountTestBackgroundKey, true)
	initAccountTestLogger(c, claim.AccountID, modelID, AccountTestModeFingerprint)

	account, testErr := s.accountRepo.GetByID(ctx, claim.AccountID)
	if testErr != nil {
		account = &Account{ID: claim.AccountID}
	}
	requestModel := accountFingerprintRequestModel(account, modelID)
	var ranking []lmfpd.AnalysisResult
	if testErr == nil {
		bindAccountTestPlatform(c, account)
		if !supportsAccountFingerprintProbe(account) || !account.IsActive() {
			testErr = errors.New("account is no longer eligible for scheduled fingerprint probing")
		} else if currentConfig, err := normalizeAccountFingerprintProbeConfig(account.Extra); err != nil {
			testErr = err
		} else if currentConfig == nil || !currentConfig.Enabled || *currentConfig != claim.Config {
			testErr = errors.New("scheduled fingerprint test skipped because the probe configuration changed")
		} else {
			challenges, err := lmfpd.GenerateChallenges(1)
			if err != nil {
				testErr = err
			} else {
				ranking, testErr = s.detectAccountFingerprint(c, account, requestModel, challenges[0])
			}
		}
	}
	if testErr != nil {
		logAccountTestError(c, testErr.Error())
	}
	actualModel := accountFingerprintActualUpstreamModel(account, requestModel)
	result := newAccountFingerprintProbeResult(actualModel, ranking, startedAt)
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(c.Request.Context()), 5*time.Second)
	defer cancel()
	return repo.SaveAccountFingerprintProbeResult(saveCtx, account, &claim, &result)
}

func (s *AccountTestService) collectAccountFingerprintSample(c *gin.Context, account *Account, modelID string, challenge lmfpd.Challenge) (lmfpd.Output, error) {
	request := c.Request
	sampleCtx, cancel := context.WithTimeout(request.Context(), 2*time.Minute)
	defer cancel()
	c.Request = request.WithContext(sampleCtx)
	sample := &accountFingerprintSample{}
	c.Set(accountTestFingerprintSampleKey, sample)
	defer func() {
		c.Request = request
		c.Set(accountTestFingerprintSampleKey, nil)
	}()

	if err := s.testOpenAIAccountConnection(c, account, modelID, challenge.Prompt, AccountTestModeDefault); err != nil {
		return lmfpd.Output{}, fmt.Errorf("fingerprint sample failed: %w", err)
	}
	answer := sample.finalText
	if answer == "" {
		answer = sample.streamedText.String()
	}
	if strings.TrimSpace(answer) == "" {
		return lmfpd.Output{}, errors.New("fingerprint sample returned no text")
	}
	return lmfpd.Output{Text: answer, ExpectedCount: challenge.ExpectedCount}, nil
}

// ListAccountFingerprintModels reads the manifest used by the SDK. The SDK
// does not expose its reference model IDs without scoring a sample.
func ListAccountFingerprintModels(ctx context.Context) ([]string, error) {
	var lastErr error
	for _, source := range lmfpd.DefaultDataURLs {
		loadCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		models, err := loadAccountFingerprintModels(loadCtx, source+"bundle.json")
		cancel()
		if err == nil {
			return models, nil
		}
		lastErr = err
	}
	return nil, fmt.Errorf("could not load the fingerprint model catalog: %w", lastErr)
}

func loadAccountFingerprintModels(ctx context.Context, manifestURL string) ([]string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, manifestURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fingerprint manifest returned HTTP %d", resp.StatusCode)
	}
	var manifest struct {
		Models []struct {
			ID string `json:"id"`
		} `json:"models"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&manifest); err != nil {
		return nil, err
	}
	models := make([]string, 0, len(manifest.Models))
	for _, model := range manifest.Models {
		if model.ID != "" {
			models = append(models, model.ID)
		}
	}
	if len(models) == 0 {
		return nil, errors.New("fingerprint manifest has no models")
	}
	return models, nil
}
