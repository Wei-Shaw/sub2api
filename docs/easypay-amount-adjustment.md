# EasyPay amount adjustments

Some EasyPay-compatible gateways add a small positive amount to distinguish
payments with the same requested amount. Their signed notification may contain
the original amount while the authenticated order query returns the amount
actually paid.

For these gateways, edit the EasyPay provider instance in payment settings and
set **Maximum payment tail adjustment (CNY)** to the largest adjustment used by
that gateway. For example, `0.03` accepts adjustments of `0.01`, `0.02`, and
`0.03` yuan. The equivalent provider configuration is:

```json
{"maxAmountAdjustment": "0.03"}
```

The default is `0` (disabled). Values must be between `0` and `0.99`, inclusive,
with at most two decimal places. This setting applies only to the selected
EasyPay instance and CNY orders. Negative adjustments, amounts beyond the limit,
invalid amounts, and fractions smaller than one cent are rejected when enabled.
Use the actual limit documented by the gateway.

With adjustments enabled, both notifications and reconciliation query the
original provider instance. A paid query must explicitly identify the matching
`out_trade_no` and a nonempty `trade_no`. Notifications still require a valid
signature and merchant identity, and any notified trade number must match the
query. Gateways that omit these order identifiers cannot use this mode.

The verified query amount is used consistently for payment confirmation. The
order's original credited amount remains unchanged: a synthetic order for
`10.00` paid as `10.02` still credits `10.00`, and records `10.02` as paid. Once
recorded, a retry must match the recorded paid amount and trade number; the
adjustment allowance cannot be applied again. Reconciliation writes the trade
number together with successful payment confirmation, after validation.

The administrator can enable or change this setting for existing pending orders
to recover matching paid transactions. The policy is read from the order's
original instance at confirmation time; it is not frozen into a new order
snapshot. Completed transactions remain subject to exact duplicate matching.

Without this setting, the existing notification and fulfillment tolerances
remain in effect. Monetary tolerance comparisons use decimal subtraction, so
the same one-cent difference has the same result at `10.00` and `20.00`. No
other provider receives the EasyPay adjustment allowance.
