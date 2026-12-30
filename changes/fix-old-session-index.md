Bug fixes:
* A session that had selected a group before it grew far beyond the cached
  articles (by more than 10000 numbers, and by more than the group's cache
  covers) emptied that cache when it read an old article: the articles
  other clients had read were fetched again, or missing offline.
