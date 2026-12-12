Bug fixes:
- With History on, an article crossposted to several groups was looked
  for by message-ID only in the first group whose overview record
  matched (the current group first); offline, when that group had only
  the overview record, the reader got 430 although another group held
  the article. A group that holds the article itself is used first now.
