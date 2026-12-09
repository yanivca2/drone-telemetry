/** Longest drone ID the server accepts (internal/contract/ids.go). */
const MAX_DRONE_ID_LEN = 64;

const DRONE_ID = /^[A-Za-z0-9][A-Za-z0-9._-]*$/;

/**
 * Reports whether id is a well-formed drone name such as drn-0042: 1 to 64
 * letters, digits, '.', '_' or '-', starting with a letter or digit. It is the
 * server's rule (contract.ValidDroneID); IDs are case-sensitive.
 */
export function isDroneId(id: string): boolean {
  return id.length <= MAX_DRONE_ID_LEN && DRONE_ID.test(id);
}
