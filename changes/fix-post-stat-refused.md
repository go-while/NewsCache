Bug fixes:
- An article posted through a news server whose account may post but
  not read (STAT refused with 502 or 480, as NewsCache refuses it for
  such a login) is posted; it was queued with "240" to the client and
  never sent, as every later try asked with STAT again.
