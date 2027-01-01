package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
)

var (
	errFPBusy      = errors.New("此账号正在检测或冷却，请稍后再试")
	errFPChanged   = errors.New("指纹集已更新，请重新选择")
	errFPPlanStale = errors.New("计划已被修改，请刷新后重试")
	errFPUnbound   = errors.New("账号身份有变或无法确认，请核对后重新保存")
)

type FPPlan struct {
	FPKey
	ID, Account, Generation           int64
	Version, Hours, Threshold, Streak int
	Attempts, Completed               int
	CycleDue                          *time.Time
	Enabled                           bool
	Last                              *time.Time
	Next                              time.Time
	Note                              string
	origin                            string
}
type FPPlanEdit struct {
	FPPlan
	Action string
}

const fpPlanCols = `p.id,p.account_id,p.model,p.effort,p.suite,p.revision,p.origin,p.hours,p.threshold,p.enabled,p.generation,p.next_at,p.last_at,p.streak,p.note,p.attempts,p.completed,p.cycle_due`

func (p *FPPlan) scan(row interface{ Scan(...any) error }) error {
	return row.Scan(&p.ID, &p.Account, &p.Model, &p.Effort, &p.Suite, &p.Version, &p.origin, &p.Hours, &p.Threshold, &p.Enabled, &p.Generation, &p.Next, &p.Last, &p.Streak, &p.Note, &p.Attempts, &p.Completed, &p.CycleDue)
}
func (s *AccountTestService) fpPlans(ctx context.Context) ([]FPPlan, error) {
	rows, err := s.fpDB.QueryContext(ctx, `SELECT `+fpPlanCols+` FROM numeric_fp_schedules p ORDER BY enabled DESC,next_at,id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []FPPlan{}
	for rows.Next() {
		var p FPPlan
		if err = p.scan(rows); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func fpPlanEligible(a *Account, origin string, samples []FPSample, p *FPPlan) error {
	if !a.IsSchedulable() {
		return errors.New("账号当前不可调度，跳过检测")
	}
	if origin != p.origin || (origin == "" && p.Threshold != 0) {
		return errFPUnbound
	}
	if len(samples) < 5 {
		return fmt.Errorf("排除同源后有 %d 条，定时检测至少需要 5 条", len(samples))
	}
	if p.Threshold != 0 {
		numeric := 0
		for _, s := range samples {
			if s.numeric() {
				numeric++
			}
		}
		if numeric < 10 {
			return fmt.Errorf("排除同源后有 %d 条可比较数值分布的样本，自动停用至少需要 10 条", numeric)
		}
	}
	return nil
}

func (s *AccountTestService) FPEditPlan(ctx context.Context, e FPPlanEdit) error {
	p := e.FPPlan
	if p.ID < 0 || (p.ID != 0 && p.Generation < 1) {
		return errFPPlanStale
	}
	var res sql.Result
	var err error
	switch e.Action {
	case "delete":
		res, err = s.fpDB.ExecContext(ctx, `DELETE FROM numeric_fp_schedules WHERE id=$1 AND generation=$2`, p.ID, p.Generation)
	case "pause":
		res, err = s.fpDB.ExecContext(ctx, `UPDATE numeric_fp_schedules SET enabled=false,streak=0,completed=0,cycle_due=NULL,generation=generation+1,note='管理员已暂停' WHERE id=$1 AND (generation=$2 OR (generation=$2+1 AND note='已领取，等待结果')) AND enabled`, p.ID, p.Generation)
	case "save":
		if p.Attempts < 1 || p.Attempts > 10 {
			return errors.New("每轮检测次数应为 1～10 次")
		}
		if !p.valid() || p.Account < 1 || p.Version < 1 || p.Hours < 1 || p.Hours > 168 || p.Threshold < 0 || p.Threshold > 5 {
			return errors.New("请选择账号、指纹集、1～168 小时间隔和有效的停用阈值")
		}
		profile, errRead := s.FPGet(ctx, p.FPKey, 0)
		if errRead != nil {
			return errRead
		}
		if profile.Version != p.Version {
			return errFPChanged
		}
		a, errRead := s.accountRepo.GetByID(ctx, p.Account)
		if errRead != nil {
			return errors.New("无法读取账号")
		}
		if errRead = fpAccount(ctx, a, p.Model); errRead != nil {
			return errRead
		}
		p.origin = fpIdentity(a)
		if errRead = fpPlanEligible(a, p.origin, fpExclude(profile.Samples, p.Account, p.origin), &p); errRead != nil {
			return errRead
		}
		args := []any{p.Account, p.Model, p.Effort, p.Suite, p.Version, p.origin, p.Hours, p.Threshold, p.Attempts}
		if p.ID == 0 {
			res, err = s.fpDB.ExecContext(ctx, `INSERT INTO numeric_fp_schedules(account_id,model,effort,suite,revision,origin,hours,threshold,attempts,enabled,next_at)
 VALUES($1,$2,$3,$4,$5,$6,$7::int,$8,$9,true,now()+$7::int*interval '1 hour') ON CONFLICT DO NOTHING`, args...)
		} else {
			res, err = s.fpDB.ExecContext(ctx, `UPDATE numeric_fp_schedules SET model=$2,effort=$3,suite=$4,revision=$5,origin=$6,hours=$7::int,threshold=$8,attempts=$9,enabled=true,
 next_at=now()+$7::int*interval '1 hour',streak=0,completed=0,cycle_due=NULL,generation=generation+1,note='计划已更新'
 WHERE account_id=$1 AND id=$10 AND generation=$11 AND NOT EXISTS
 (SELECT 1 FROM numeric_fp_schedules WHERE account_id=$1 AND model=$2 AND effort=$3 AND suite=$4 AND id<>$10)`, append(args, p.ID, p.Generation)...)
		}
	default:
		return errors.New("无效的计划操作")
	}
	if err != nil {
		return errors.New("保存计划失败")
	}
	n, err := res.RowsAffected()
	if err != nil || n != 1 {
		return errors.New("计划已存在或状态发生变化，请刷新后重试")
	}
	return nil
}

// Claim at most one plan per tick. Advance the deadline before any network I/O.
// The old streak is only restored by a successful, generation-matched completion.
const fpClaimSQL = `WITH due AS (
 SELECT id,streak,CASE WHEN cycle_due>now() THEN completed ELSE 0 END AS progress,
 CASE WHEN cycle_due>now() THEN cycle_due ELSE now()+hours*interval '1 hour' END AS deadline
 FROM numeric_fp_schedules WHERE enabled AND next_at<=now()
 AND NOT EXISTS (SELECT 1 FROM numeric_fp_account_locks l
 WHERE l.account_key=coalesce(nullif(origin,''),'local:' || account_id::text) AND l.available_at>now())
 ORDER BY next_at,id LIMIT 1 FOR UPDATE SKIP LOCKED
) UPDATE numeric_fp_schedules AS p SET next_at=due.deadline,completed=0,cycle_due=NULL,generation=p.generation+1,
 streak=0,last_at=now(),note='已领取，等待结果' FROM due WHERE p.id=due.id RETURNING ` + fpPlanCols + `,due.streak,due.progress`

func (s *AccountTestService) fpTick(parent context.Context) {
	ctx, cancel := context.WithTimeout(parent, 210*time.Second)
	defer cancel()
	var p FPPlan
	var previous, progress int
	err := s.fpDB.QueryRowContext(ctx, fpClaimSQL).Scan(&p.ID, &p.Account, &p.Model, &p.Effort, &p.Suite, &p.Version, &p.origin, &p.Hours, &p.Threshold, &p.Enabled, &p.Generation, &p.Next, &p.Last, &p.Streak, &p.Note, &p.Attempts, &p.Completed, &p.CycleDue, &previous, &progress)
	if errors.Is(err, sql.ErrNoRows) {
		return
	}
	if err != nil {
		logger.LegacyPrintf("service.numeric_fp", "claim: %v", err)
		return
	}
	p.Streak = previous
	p.Completed = progress
	result, checkErr := s.fpCheck(ctx, FPRequest{FPKey: p.FPKey, Account: p.Account, Version: p.Version, Mode: "verify"}, &p)
	finish, done := context.WithTimeout(context.Background(), 12*time.Second)
	defer done()
	if parent.Err() != nil {
		checkErr = errors.New("服务停止，已跳过自动处理")
	}
	if err = s.fpFinish(finish, p, result, checkErr); err != nil {
		logger.LegacyPrintf("service.numeric_fp", "schedule=%d completion failed: %v", p.ID, err)
	}
}

// Atypical responses still contribute to comparison and warnings. Keep the
// original prompt requirements for decisions that affect account availability.
func fpStreak(p FPPlan, r FPResult) int {
	if r.State != "shift" || r.Mode != "verify" || r.Account != p.Account || r.PlanID != p.ID ||
		r.FPKey != p.FPKey || r.Version != p.Version || r.Sample.Origin != p.origin || r.NumericUsable < 5 ||
		(p.Threshold != 0 && (r.NumericUsable < 10 || len(r.Sample.Numbers) != 328 || r.Sample.Extra || r.Sample.outside() != 0)) {
		return 0
	}
	return p.Streak + 1
}

// Only count alternatives with independent credentials and the same target model.
func fpAlternatives(ctx context.Context, a *Account, others []Account, model string) []*Account {
	var backups []*Account
	missing := map[int64]bool{}
	for _, id := range a.GroupIDs {
		missing[id] = true
	}
	for i := range others {
		b := &others[i]
		if b.ID == a.ID || !b.IsSchedulable() || fpAccount(ctx, b, model) != nil || fpIdentity(b) == "" || fpIdentity(b) == fpIdentity(a) {
			continue
		}
		mapped := model
		if !b.IsOpenAIPassthroughEnabled() {
			mapped = b.GetMappedModel(model)
		}
		if normalizeOpenAIModelForUpstream(b, mapped) != model {
			continue
		}
		if len(a.GroupIDs) == 0 && len(b.GroupIDs) == 0 {
			return []*Account{b}
		}
		before := len(missing)
		for _, g := range b.GroupIDs {
			delete(missing, g)
		}
		if len(missing) < before {
			backups = append(backups, b)
		}
		if len(a.GroupIDs) > 0 && len(missing) == 0 {
			break
		}
	}
	if len(missing) > 0 {
		return nil
	}
	return backups
}

func (s *AccountTestService) fpFinish(ctx context.Context, p FPPlan, l FPLog, checkErr error) error {
	if errors.Is(checkErr, errFPBusy) {
		_, err := s.fpDB.ExecContext(ctx, `UPDATE numeric_fp_schedules SET next_at=now()+interval '2 minutes',streak=$3,completed=$4,cycle_due=$5,note='等待此账号冷却' WHERE id=$1 AND generation=$2 AND enabled`, p.ID, p.Generation, p.Streak, p.Completed, p.Next)
		return err
	}
	streak := 0
	enabled := true
	note := ""
	if checkErr != nil {
		note = checkErr.Error()
		enabled = !errors.Is(checkErr, errFPChanged) && !errors.Is(checkErr, errFPUnbound)
	} else {
		streak = fpStreak(p, l.Result)
		note = l.Result.Message
	}
	var candidate *Account
	var backups []*Account
	if p.Threshold >= 1 && streak >= p.Threshold && l.ID > 0 {
		enabled = false
		note = "无法确认账号状态和各分组的独立替代账号，未停用"
		accounts, err := s.accountRepo.ListSchedulableByPlatform(ctx, PlatformOpenAI)
		if err == nil {
			for i := range accounts {
				a := &accounts[i]
				if a.ID == p.Account && fpAccount(ctx, a, p.Model) == nil && a.IsSchedulable() && p.origin != "" && fpIdentity(a) == p.origin {
					backups = fpAlternatives(ctx, a, accounts, p.Model)
					if len(backups) > 0 {
						candidate = a
					}
					break
				}
			}
		}
	}
	tx, err := s.fpDB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var current int
	err = tx.QueryRowContext(ctx, `SELECT revision FROM numeric_fp_schedules WHERE id=$1 AND generation=$2 AND enabled FOR UPDATE`, p.ID, p.Generation).Scan(&current)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	} // Removed or paused during the request.
	if err != nil {
		return err
	}
	if current != p.Version {
		return errFPPlanStale
	}
	if candidate != nil {
		// Serialize the final version check with new profile inserts, and hold the
		// specific alternative accounts and their memberships through commit.
		if _, err = tx.ExecContext(ctx, "LOCK TABLE numeric_fp_versions IN SHARE MODE"); err != nil {
			return err
		}
		for _, a := range append(backups, candidate) {
			var id int64
			err = tx.QueryRowContext(ctx, `SELECT id FROM accounts WHERE id=$1 AND updated_at=$2 AND schedulable AND deleted_at IS NULL AND status='active' FOR SHARE`, a.ID, a.UpdatedAt).Scan(&id)
			if errors.Is(err, sql.ErrNoRows) {
				candidate = nil
				break
			}
			if err != nil {
				return err
			}
			rows, err := tx.QueryContext(ctx, `SELECT group_id FROM account_groups WHERE account_id=$1 FOR SHARE`, a.ID)
			if err != nil {
				return err
			}
			groups := map[int64]bool{}
			for rows.Next() {
				var g int64
				if err = rows.Scan(&g); err != nil {
					_ = rows.Close()
					return err
				}
				groups[g] = true
			}
			_ = rows.Close()
			if err = rows.Err(); err != nil {
				return err
			}
			if len(groups) != len(a.GroupIDs) {
				candidate = nil
				break
			}
			for _, g := range a.GroupIDs {
				if !groups[g] {
					candidate = nil
					break
				}
			}
			if candidate == nil {
				break
			}
		}
	}
	var latest int
	err = tx.QueryRowContext(ctx, `SELECT coalesce(max(revision),0) FROM numeric_fp_versions WHERE model=$1 AND effort=$2 AND suite=$3`, p.Model, p.Effort, p.Suite).Scan(&latest)
	if err != nil {
		return err
	}
	if latest != p.Version {
		enabled = false
		candidate = nil
		streak = 0
		note = "指纹集已更新，请重新绑定"
	}
	paused := false
	if candidate != nil {
		// Changes to the account since the capacity check invalidate the decision.
		res, err := tx.ExecContext(ctx, `UPDATE accounts SET schedulable=false,updated_at=now() WHERE id=$1 AND updated_at=$2 AND deleted_at IS NULL AND schedulable AND status='active' AND platform='openai' AND type='oauth'`, p.Account, candidate.UpdatedAt)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 1 {
			if _, err = tx.ExecContext(ctx, `INSERT INTO scheduler_outbox(event_type,account_id) VALUES($1,$2)`, SchedulerOutboxEventAccountChanged, p.Account); err != nil {
				return err
			}
			if _, err = tx.ExecContext(ctx, `UPDATE numeric_fp_schedules SET enabled=false,streak=0,completed=0,cycle_due=NULL,generation=generation+1,note='同账号触发自动停用，计划暂停' WHERE account_id=$1 AND id<>$2 AND enabled`, p.Account, p.ID); err != nil {
				return err
			}
			paused = true
			note = fmt.Sprintf("行为偏离 %d 次，已关闭账号调度，请到账号管理复核", streak)
		} else {
			note = "账号状态有变，未停用"
		}
	}
	if streak > 0 && enabled {
		note = fmt.Sprintf("连续 %d 次行为偏离 · %s", streak, note)
	}
	if !enabled {
		note = "计划暂停 · " + note
	}
	// Only complete comparisons can continue a cycle. No retries for errors or rate limits.
	done := 0
	var deadline *time.Time
	if enabled && checkErr == nil && p.Completed+1 < p.Attempts && (l.Result.State == "shift" || l.Result.State == "consistent" || l.Result.State == "review") && time.Now().Add(FPPeriod*time.Second).Before(p.Next) {
		done = p.Completed + 1
		deadline = &p.Next
	}
	if _, err = tx.ExecContext(ctx, `UPDATE numeric_fp_schedules SET enabled=$2,streak=$3,note=$4,completed=$5,cycle_due=$6,
 next_at=CASE WHEN $5::int>0 THEN now()+$7::int*interval '1 second' ELSE next_at END,generation=generation+1 WHERE id=$1`, p.ID, enabled, streak, note, done, deadline, FPPeriod); err != nil {
		return err
	}
	if l.ID > 0 {
		res, err := tx.ExecContext(ctx, `UPDATE numeric_fp_runs SET result=jsonb_set(result,'{Decision}',to_jsonb($2::text)) WHERE id=$1`, l.ID, note)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return errors.New("missing fingerprint log")
		}
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	if paused {
		logger.LegacyPrintf("service.numeric_fp", "paused account=%d plan=%d run=%d after %d shifts", p.Account, p.ID, l.ID, streak)
		if syncer, ok := s.accountRepo.(interface{ RefreshFingerprintSchedulerSnapshot(context.Context, int64) }); ok {
			syncer.RefreshFingerprintSchedulerSnapshot(ctx, p.Account)
		}
	}
	return nil
}
