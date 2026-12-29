package usagestats

// CanPreaggregateTrend reports whether the calendar aggregates cover the trend dimensions.
func (f UsageLogFilters) CanPreaggregateTrend(granularity string) bool {
	return (granularity == "day" || granularity == "hour") &&
		f.UserID == 0 && f.APIKeyID == 0 && f.AccountID == 0 && f.GroupID == 0 &&
		f.Model == "" && f.RequestType == nil && f.Stream == nil &&
		f.BillingType == nil && f.BillingMode == "" &&
		f.UpstreamModelMismatch == nil && f.NativeCompactionV2 == nil
}
