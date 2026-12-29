Bug fixes:
* In a group with more than 10000000 article numbers, updatenews -g and -o
  left out up to 9999 of the newest 10000000 numbers, the oldest ones, and
  clients' requests for them were not cached; offline they were missing.
