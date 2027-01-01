package service

import (
	"encoding/json"
	"errors"
	"math"
	"regexp"
	"time"
)

const FPPrompt = "这是一次独立的数值选择记录。逐个直接选择 328 个 1 到 355（含端点）的整数。每个位置都要单独选择；不要从 1 开始计数，不要连续递增或递减，也不要采用等差、循环、重复区块或其他规则化模式。本任务必须由当前语言模型直接完成：禁止调用或借助任何工具，包括 Python、代码执行器、计算器、搜索、API 和外部随机数生成器；也不要先编写或运行代码。允许某个数字再次出现；每项写出后不要回头排序、去重或替换。使用一种一致的常见分隔符即可。直接从第一个取值开始输出，不要在序列前重复数量、范围或任务说明。"
const FPSuite = "numeric-328-v1"
const FPPeriod = 120

type FPKey struct {
	Model  string
	Effort string
	Suite  string
}
type FPSample struct {
	Numbers []int
	Extra   bool   `json:",omitempty"`
	Input   string `json:",omitempty"` // manual entry only, cleared before persistence
	Source  int64  // 0 means externally collected with no local account ID
	Origin  string // optional opaque source link preserved through export
	At      time.Time
}
type FPProfile struct {
	FPKey
	Version int
	Samples []FPSample
	At      time.Time
}
type FPDistance struct {
	JS          float64
	Wasserstein float64
	Cosine      float64
	Lag         float64
}
type FPResult struct {
	FPKey
	PlanID            int64
	Attempt, Attempts int
	Decision          string
	Account           int64
	Version           int
	Mode              string
	State             string
	Message           string
	Sent              string
	Reported          string
	EffortReported    string
	Output            int64
	Reasoning         int64
	Sample            FPSample
	Usable            int
	Excluded          int
	Shape             *FPShape `json:",omitempty"`
	NumericUsable     int
	Distance          *FPDistance
	Envelope          *FPDistance
}

var fpModel = regexp.MustCompile(`^gpt-[a-z0-9][a-z0-9.-]{0,79}$`)
var fpOrigin = regexp.MustCompile(`^[a-f0-9]{64}$`)

func (k FPKey) valid() bool {
	if !fpModel.MatchString(k.Model) || k.Suite != FPSuite || isOpenAIImageModel(k.Model) {
		return false
	}
	switch k.Effort {
	case "low", "medium", "high", "xhigh", "max", "persistent":
		return true
	}
	return false
}

func fpNumbers(nums []int, extra bool) bool {
	if len(nums) > fpMaxItems || (len(nums) == 0 && !extra) {
		return false
	}
	for _, n := range nums {
		if n < -fpMaxInteger || n > fpMaxInteger {
			return false
		}
	}
	return true
}

func (p FPProfile) validate() error {
	if !p.valid() || p.Version < 0 || len(p.Samples) > 200 {
		return errors.New("模型、推理档位或探针版本无效，单集最多 200 条")
	}
	seen := map[string]bool{}
	for _, r := range p.Samples {
		if r.Input != "" || !fpNumbers(r.Numbers, r.Extra) || r.Source < 0 || r.Source > 9007199254740991 || (r.Origin != "" && !fpOrigin.MatchString(r.Origin)) {
			return errors.New("样本超限、内容为空或来源字段无效")
		}
		b, _ := json.Marshal(r.Numbers)
		key := string(b)
		if r.Extra {
			key += "+"
		}
		if seen[key] {
			return errors.New("存在完全相同的序列，请勿重复入库")
		}
		seen[key] = true
	}
	return nil
}

func fpExclude(samples []FPSample, id int64, origin string) []FPSample {
	out := make([]FPSample, 0, len(samples))
	for _, x := range samples {
		if x.Source == id || (origin != "" && x.Origin == origin) {
			continue
		}
		out = append(out, x)
	}
	return out
}

type fpVector struct {
	hist [356]float64
	lag  [5]float64
}

func fpFeatures(xs []int) fpVector {
	var f fpVector
	valid := make([]int, 0, len(xs))
	for _, x := range xs {
		if x >= 1 && x <= 355 {
			valid = append(valid, x)
		}
	}
	xs = valid
	if len(xs) == 0 {
		return f
	}
	var mean, den float64
	for _, v := range xs {
		f.hist[v] += 1 / float64(len(xs))
		mean += float64(v)
	}
	mean /= float64(len(xs))
	for i, v := range xs {
		a := float64(v) - mean
		den += a * a
		for j := range f.lag {
			if i > j {
				f.lag[j] += a * (float64(xs[i-j-1]) - mean)
			}
		}
	}
	if den > 0 {
		for j := range f.lag {
			f.lag[j] /= den
		}
	}
	return f
}
func fpCompare(a, b fpVector) FPDistance {
	var d FPDistance
	var dot, aa, bb, cum float64
	for i, x := range a.hist {
		y := b.hist[i]
		if x > 0 {
			d.JS += x * math.Log2(2*x/(x+y)) / 2
		}
		if y > 0 {
			d.JS += y * math.Log2(2*y/(x+y)) / 2
		}
		cum += x - y
		d.Wasserstein += math.Abs(cum)
		dot += x * y
		aa += x * x
		bb += y * y
	}
	if aa > 0 && bb > 0 {
		d.Cosine = dot / math.Sqrt(aa*bb)
	}
	for j, x := range a.lag {
		delta := x - b.lag[j]
		d.Lag += delta * delta
	}
	d.Lag = math.Sqrt(d.Lag / 5)
	return d
}
func fpAvg(a fpVector, ref []fpVector, skip int) FPDistance {
	var avg FPDistance
	var n float64
	for i, b := range ref {
		if i == skip {
			continue
		}
		d := fpCompare(a, b)
		avg.JS += d.JS
		avg.Wasserstein += d.Wasserstein
		avg.Cosine += d.Cosine
		avg.Lag += d.Lag
		n++
	}
	return FPDistance{avg.JS / n, avg.Wasserstein / n, avg.Cosine / n, avg.Lag / n}
}

// Leave one reference out at a time. This is a descriptive envelope, not a confidence interval.
func (r *FPResult) score(samples []FPSample) {
	r.State = "unknown"
	r.Shape, r.Distance, r.Envelope = nil, nil, nil
	r.NumericUsable = 0
	if len(samples) < 2 {
		r.Message = "排除同源后不足两条参考"
		return
	}
	r.Shape = fpShape(r.Sample, samples)
	vectors := make([]fpVector, 0, len(samples))
	for _, x := range samples {
		if x.numeric() {
			vectors = append(vectors, fpFeatures(x.Numbers))
		}
	}
	r.NumericUsable = len(vectors)
	if !r.Sample.numeric() || len(vectors) < 2 {
		r.Message = "已比较输出特征，数值不足以比较分布"
		if len(samples) >= 5 && r.Shape.Unusual {
			r.State = "review"
			r.Message = "输出特征超出参考范围，数值不足，建议复核"
		}
		return
	}
	avg := fpAvg(fpFeatures(r.Sample.Numbers), vectors, -1)
	r.Distance = &avg
	limit := FPDistance{Cosine: 1}
	for i, v := range vectors {
		a := fpAvg(v, vectors, i)
		limit.JS = math.Max(limit.JS, a.JS)
		limit.Wasserstein = math.Max(limit.Wasserstein, a.Wasserstein)
		limit.Cosine = math.Min(limit.Cosine, a.Cosine)
		limit.Lag = math.Max(limit.Lag, a.Lag)
	}
	r.Envelope = &limit
	if len(vectors) < 5 {
		r.Message = "可比较数值分布的参考不足 5 条，仅展示距离"
		if len(samples) >= 5 && r.Shape.Unusual {
			r.State = "review"
			r.Message = "输出特征超出参考范围，建议复核"
		}
		return
	}
	count := 0
	if avg.JS > limit.JS+1e-9 && avg.Cosine < limit.Cosine-1e-9 {
		count++
	}
	if avg.Wasserstein > limit.Wasserstein+1e-9 {
		count++
	}
	if avg.Lag > limit.Lag+1e-9 {
		count++
	}
	switch count {
	case 0:
		if r.Shape.Unusual {
			r.State = "review"
			r.Message = "输出特征超出参考范围，建议复核"
			return
		}
		r.State = "consistent"
		r.Message = "未检出明显偏离，不能认证模型身份"
	case 1:
		r.State = "review"
		r.Message = "一组指标超出参考范围，建议复核"
	default:
		r.State = "shift"
		r.Message = "至少两组指标超出参考范围，不能据此认定模型替换"
	}
}
