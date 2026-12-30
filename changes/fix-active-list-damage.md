Bug fixes:
* When a refresh of the active list found the old one damaged, LIST ACTIVE
  and NEWGROUPS were answered with an empty list for up to a minute. The
  list is fetched again at once now.
