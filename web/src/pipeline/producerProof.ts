/**
 * What a producer shows the server to claim a room's media: the creator's
 * owner token when this browser made the room, or the seat it holds in it.
 * Plain data, so it rides a remux job into its Web Worker.
 */
export interface ProducerProof {
  ownerToken?: string
  memberId?: string
  capability?: string
}

const seats = new Map<string, { memberId: string; capability: string }>()

/** The room page records its seat here as soon as it has one, and clears it on the way out. */
export function rememberSeat(roomID: string, seat: { memberId: string; capability: string } | null): void {
  if (seat && seat.memberId && seat.capability) seats.set(roomID, seat)
  else seats.delete(roomID)
}

export function producerProofFor(roomID: string): ProducerProof {
  let ownerToken = ''
  try { ownerToken = localStorage.getItem(`ss.owner.${roomID}`) || '' } catch {}
  const seat = seats.get(roomID)
  return seat ? { ...(ownerToken ? { ownerToken } : {}), ...seat } : ownerToken ? { ownerToken } : {}
}
