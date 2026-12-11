const LEGACY_CPA_INSTANCE_ID = '00000000-0000-7000-8000-000000000000'

export function supportsActiveQuotaForInstance(instanceId: string | undefined): boolean {
  return !instanceId || instanceId === LEGACY_CPA_INSTANCE_ID
}

export function quotaIdentityKey(instanceId: string | undefined, authIndex: string): string {
  return instanceId ? `${instanceId}\u0000${authIndex}` : authIndex
}

export function parseQuotaIdentityKey(key: string): { instanceId?: string; authIndex: string } {
  const separator = key.indexOf('\u0000')
  return separator < 0
    ? { authIndex: key }
    : { instanceId: key.slice(0, separator), authIndex: key.slice(separator + 1) }
}
