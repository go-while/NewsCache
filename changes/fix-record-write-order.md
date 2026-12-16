Bug fixes:
- A process killed while it stored, replaced or dropped an article in
  a group's spool database (SIGKILL, the OOM killer) no longer leaves
  the index pointing at a freed or half-written record, which made the
  next reader move the group's whole database aside or, rarely, serve
  another article's text under that number.
