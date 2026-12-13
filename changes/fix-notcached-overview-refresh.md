Bug fixes:
- A group with `Options not-cached` that a client selects again after
  `GroupTimeout` fetches its overview records anew, as documented: an
  article cancelled on the news server no longer stays in `OVER` and
  `STAT` for the rest of the connection when the group's first and last
  numbers are unchanged.
