Bug fixes:
- A process killed while it updated or removed the oldest message-ID
  of a history bucket no longer makes the next lookup move that whole
  history shard (a sixteenth of the message-ID history) aside as
  damaged.
