Bug fixes:
- With User and Password set, a news server's posting permission comes
  from CAPABILITIES after the login: with setpostflag (the default) the
  groups of a server that greets with 201 but lets the account post were
  all listed read-only (LIST ACTIVE 'n'), and those of a server that
  takes posting away at login writable.
