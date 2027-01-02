package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
)

type FPEntry struct {
	FPKey
	Version int
	Count   int
	At      time.Time
}
type FPTarget struct {
	ID          int64
	Name        string
	Schedulable bool
	Wait        int
	Running     bool
}
type FPLog struct {
	ID     int64
	At     time.Time
	Result FPResult
}
type FPView struct {
	Prompt   string
	Suite    string
	Profiles []FPEntry
	Accounts []FPTarget
	History  []FPLog
	Plans    []FPPlan
}
type FPRequest struct {
	FPKey
	Version int
	Mode    string
	Account int64
}

// Matches the key used by fpClaimSQL. Never expose the upstream identity in the cooldown view.
func fpAccountKey(id int64, origin string) string {
	if origin != "" {
		return origin
	}
	return fmt.Sprintf("local:%d", id)
}

type fpCooldown struct {
	wait    int
	running bool
}

func (s *AccountTestService) fpCooldowns(ctx context.Context) (map[string]fpCooldown, error) {
	rows, err := s.fpDB.QueryContext(ctx, `SELECT account_key,ceil(extract(epoch FROM available_at-now()))::int,owner<>'' FROM numeric_fp_account_locks WHERE available_at>now()`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := make(map[string]fpCooldown)
	for rows.Next() {
		var key string
		var c fpCooldown
		if err := rows.Scan(&key, &c.wait, &c.running); err != nil {
			return nil, err
		}
		out[key] = c
	}
	return out, rows.Err()
}

func (s *AccountTestService) FPView(ctx context.Context) (*FPView, error) {
	d := &FPView{Prompt: FPPrompt, Suite: FPSuite, Profiles: []FPEntry{}, Accounts: []FPTarget{}, History: []FPLog{}}
	accounts, err := s.accountRepo.ListByPlatform(ctx, PlatformOpenAI)
	if err != nil {
		return nil, err
	}
	cooldowns, err := s.fpCooldowns(ctx)
	if err != nil {
		return nil, err
	}
	for i := range accounts {
		a := &accounts[i]
		if a.IsOpenAIOAuth() && !a.IsShadow() && !a.IsOpenAIAgentIdentity() && !a.IsSyntheticUITest() {
			c := cooldowns[fpAccountKey(a.ID, fpIdentity(a))]
			d.Accounts = append(d.Accounts, FPTarget{ID: a.ID, Name: a.Name, Schedulable: a.IsSchedulable(), Wait: c.wait, Running: c.running})
		}
	}
	rows, err := s.fpDB.QueryContext(ctx, `SELECT model,effort,suite,revision,jsonb_array_length(samples),created_at FROM numeric_fp_versions WHERE suite=$1 ORDER BY model,effort,revision DESC`, FPSuite)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var e FPEntry
		if err = rows.Scan(&e.Model, &e.Effort, &e.Suite, &e.Version, &e.Count, &e.At); err != nil {
			return nil, err
		}
		d.Profiles = append(d.Profiles, e)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	history, err := s.fpDB.QueryContext(ctx, `SELECT id,created_at,result FROM numeric_fp_runs ORDER BY id DESC LIMIT 100`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = history.Close() }()
	for history.Next() {
		var row FPLog
		var raw []byte
		if err = history.Scan(&row.ID, &row.At, &raw); err != nil {
			return nil, err
		}
		if err = json.Unmarshal(raw, &row.Result); err != nil {
			return nil, err
		}
		d.History = append(d.History, row)
	}
	if err = history.Err(); err != nil {
		return nil, err
	}
	d.Plans, err = s.fpPlans(ctx)
	return d, err
}

func (s *AccountTestService) FPGet(ctx context.Context, k FPKey, version int) (FPProfile, error) {
	p := FPProfile{FPKey: k}
	if !k.valid() || version < 0 {
		return p, errors.New("无效的指纹集")
	}
	var raw []byte
	err := s.fpDB.QueryRowContext(ctx, `SELECT revision,samples,created_at FROM numeric_fp_versions WHERE model=$1 AND effort=$2 AND suite=$3 AND ($4::int=0 OR revision=$4) ORDER BY revision DESC LIMIT 1`, k.Model, k.Effort, k.Suite, version).Scan(&p.Version, &raw, &p.At)
	if errors.Is(err, sql.ErrNoRows) {
		return p, errors.New("指纹集不存在，请先建库")
	}
	if err != nil {
		return p, errors.New("读取指纹集失败")
	}
	if json.Unmarshal(raw, &p.Samples) != nil {
		return p, errors.New("指纹集数据异常")
	}
	return p, p.validate()
}

// Append immutable revisions. Two writers cannot silently overwrite one another.
func (s *AccountTestService) FPSave(ctx context.Context, p FPProfile) (FPProfile, error) {
	for i := range p.Samples {
		x := &p.Samples[i]
		if x.Input != "" {
			if len(x.Numbers) != 0 || x.Extra {
				return p, errors.New("请勿同时提交文本和已解析样本")
			}
			x.Numbers, x.Extra = fpParse(x.Input)
			x.Input = ""
		}
		if x.Extra && x.Numbers == nil {
			x.Numbers = []int{}
		}
	}
	if err := p.validate(); err != nil {
		return p, err
	}
	if p.Samples == nil {
		p.Samples = []FPSample{}
	}
	origins := make(map[int64]string)
	var ids []int64
	for _, x := range p.Samples {
		if _, known := origins[x.Source]; !known && x.Source != 0 && x.Origin == "" {
			ids = append(ids, x.Source)
			origins[x.Source] = ""
		}
	}
	if len(ids) > 0 {
		accounts, err := s.accountRepo.GetByIDs(ctx, ids)
		if err != nil {
			return p, errors.New("无法核对样本来源，请稍后再试")
		}
		for _, a := range accounts {
			if a != nil {
				origins[a.ID] = fpIdentity(a)
			}
		}
	}
	for i := range p.Samples {
		x := &p.Samples[i]
		if x.At.IsZero() {
			x.At = time.Now().UTC()
		}
		if x.Source != 0 && x.Origin == "" {
			x.Origin = origins[x.Source]
		}
	}
	raw, err := json.Marshal(p.Samples)
	if err != nil {
		return p, errors.New("无法编码样本")
	}
	err = s.fpDB.QueryRowContext(ctx, `INSERT INTO numeric_fp_versions(model,effort,suite,revision,samples)
 SELECT $1,$2,$3,$4::int+1,$5::jsonb WHERE $4::int=(SELECT coalesce(max(revision),0) FROM numeric_fp_versions WHERE model=$1 AND effort=$2 AND suite=$3)
 ON CONFLICT DO NOTHING RETURNING revision,created_at`, p.Model, p.Effort, p.Suite, p.Version, string(raw)).Scan(&p.Version, &p.At)
	if errors.Is(err, sql.ErrNoRows) {
		return p, errors.New("版本已变更，请刷新后重试")
	}
	if err != nil {
		return p, errors.New("保存指纹集失败")
	}
	return p, nil
}

func (s *AccountTestService) fpStore(ctx context.Context, r FPResult) (FPLog, error) {
	raw, err := json.Marshal(r)
	log := FPLog{Result: r}
	if err != nil {
		return log, errors.New("结果编码失败")
	}
	err = s.fpDB.QueryRowContext(ctx, `INSERT INTO numeric_fp_runs(result) VALUES($1::jsonb) RETURNING id,created_at`, string(raw)).Scan(&log.ID, &log.At)
	if err != nil {
		return log, errors.New("未能保存结果，请勿立即重复请求")
	}
	return log, nil
}

func (s *AccountTestService) FPCheck(ctx context.Context, q FPRequest) (FPLog, error) {
	return s.fpCheck(ctx, q, nil)
}

func (s *AccountTestService) fpCheck(ctx context.Context, q FPRequest, plan *FPPlan) (FPLog, error) {
	var zero FPLog
	if q.Mode != "capture" && q.Mode != "verify" || q.Account <= 0 || q.Version < 1 {
		return zero, errors.New("请选择账号与指纹集")
	}
	p, err := s.FPGet(ctx, q.FPKey, 0)
	if err != nil {
		return zero, err
	}
	if p.Version != q.Version {
		return zero, errFPChanged
	}
	a, err := s.accountRepo.GetByID(ctx, q.Account)
	if err != nil {
		return zero, errors.New("账号不可用")
	}
	if err = fpAccount(ctx, a, q.Model); err != nil {
		return zero, err
	}
	origin := fpIdentity(a)
	samples := fpExclude(p.Samples, a.ID, origin)
	r := FPResult{FPKey: q.FPKey, Account: a.ID, Version: q.Version, Mode: q.Mode, Sample: FPSample{Source: a.ID, Origin: origin, At: time.Now().UTC()}, Usable: len(samples), Excluded: len(p.Samples) - len(samples)}
	if plan != nil {
		r.PlanID = plan.ID
		r.Attempt, r.Attempts = plan.Completed+1, plan.Attempts
		if err := fpPlanEligible(a, origin, samples, plan); err != nil {
			return zero, err
		}
	}
	mapped := q.Model
	if !a.IsOpenAIPassthroughEnabled() {
		mapped = a.GetMappedModel(q.Model)
	}
	r.Sent = normalizeOpenAIModelForUpstream(a, mapped)
	if r.Sent != q.Model {
		r.State = "mapping"
		r.Message = "本地映射改变了目标型号，未发请求"
		return s.fpStore(ctx, r)
	}
	if q.Mode == "verify" && len(samples) < 2 {
		return zero, fmt.Errorf("已排除同源样本 %d 条，可用 %d 条，至少需要 2 条，未发送请求", r.Excluded, r.Usable)
	}
	// Cross-process lease survives a restart. A crash leaves the safety delay in place.
	key := fpAccountKey(a.ID, origin)
	owner := uuid.NewString()
	var locked bool
	err = s.fpDB.QueryRowContext(ctx, `INSERT INTO numeric_fp_account_locks (account_key,owner,available_at)
 VALUES ($1,$2,now()+interval '6 minutes')
 ON CONFLICT (account_key) DO UPDATE SET owner=excluded.owner,available_at=excluded.available_at
 WHERE numeric_fp_account_locks.available_at<=now() RETURNING true`, key, owner).Scan(&locked)
	if errors.Is(err, sql.ErrNoRows) {
		return zero, errFPBusy
	}
	if err != nil || !locked {
		return zero, errors.New("获取检测锁失败")
	}
	wait := FPPeriod
	defer func() {
		release, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		_, _ = s.fpDB.ExecContext(release, `UPDATE numeric_fp_account_locks SET owner='',available_at=now()+$3::int*interval '1 second' WHERE account_key=$1 AND owner=$2`, key, owner, wait)
	}()
	if plan != nil {
		var active bool
		if err := s.fpDB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM numeric_fp_schedules WHERE id=$1 AND generation=$2 AND enabled)`, plan.ID, plan.Generation).Scan(&active); err != nil || !active {
			return zero, errors.New("计划已变更，未发送")
		}
	}
	probe, cancel := context.WithTimeout(ctx, 180*time.Second)
	defer cancel()
	s.fpSend(probe, a, &r)
	if r.State == "limited" {
		wait = 900
	}
	if ctx.Err() != nil {
		r.State = "cancelled"
		r.Message = "已中止，可能产生用量"
	} else if r.State == "collected" && q.Mode == "verify" {
		r.score(samples)
	}
	persist, finish := context.WithTimeout(context.Background(), 5*time.Second)
	defer finish()
	return s.fpStore(persist, r)
}
