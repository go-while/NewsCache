Bug fixes:
- In cached groups, overview records far below the cached range, which are
  passed on without being stored, are fetched anew after `GroupTimeout`. An
  article cancelled on the news server stayed in `OVER` and `STAT` for the
  rest of the connection when the group's first and last numbers were
  unchanged.
