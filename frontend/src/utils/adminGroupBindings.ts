import type { Group } from '@/types'

export function canBindAccountToGroup(group: Pick<Group, 'platform' | 'account_binding_allowed'>, isSimpleMode: boolean): boolean {
  return !isSimpleMode || group.platform !== 'composite' || group.account_binding_allowed === true
}
