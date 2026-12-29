#ifndef __NVNewsgroup_h__
#define __NVNewsgroup_h__

#include <stdio.h>
#include <sys/stat.h>
#include <sys/types.h>
#include <sys/file.h>
#include <unistd.h>
#include <utime.h>
#include <errno.h>
#include <time.h>
#include <fcntl.h>
#include <stdlib.h>
#include <stdint.h>

#include <iostream>
#include <fstream>
#include <string>

#include "config.h"
#include "Debug.h"
#include "util.h"
#include "NVArray.h"
#include "Newsgroup.h"

/**
 * \class NVNewsgroup
 * \author Thomas Gschwind
 *
 * \bug Documentation is missing.
 */
class NVNewsgroup:public Newsgroup, protected NVArray {
  protected:
	bool lock_for_retirement() const override { return true; }
	void require_named() {
		if (!is_named_file(true))
			throw SystemError(std::string("group database was retired: ") + name(),
					  ENOENT, ERROR_LOCATION);
	}
	void sprintover(std::ostream & os, artnum_t nbr);
	bool stored_over(artnum_t nbr, std::string &over);
	std::string recordmsgid(const char *data, size_t szdata);
	void dropbad(artnum_t nbr, const std::string &bad);

	enum {
		hasarticle = 0x1,
		overview = 0x2,
		article = 0x3,
		bigarticle = 0x4
	};

	// A record is its type (overview, article, bigarticle), then text
	// ending in its only NUL.
	virtual bool valid_record(const char *data, size_t szdata) {
		return szdata >= 2 && data[szdata - 1] == '\0' &&
		    (data[0] == overview || data[0] == article ||
		     data[0] == bigarticle) &&
		    memchr(data + 1, '\0', szdata - 2) == NULL;
	}

	char _SpoolDirectory[MAXPATHLEN];

	// The group's article numbers on the news server, from setsize.
	// The spool's index (NVArray) covers only the part clients asked
	// for (see cover), at most the newest MAX_INDEX_SPAN numbers and
	// the rest of the first one's chunk.
	artnum_t _gfirst, _glast;
	int _ghave;

	/*
	 * Which parts of the index were synchronized with the news server
	 * and when, one entry per OVERVIEW_CHUNK numbers, stored after the
	 * index table (NVArray::sextra). Older versions ignore it and drop
	 * it when they resize the index; then everything counts as not
	 * synchronized yet.
	 */
	struct SyncHdr {
		uint64_t magic;
		uint64_t chunk;		// OVERVIEW_CHUNK when written
		uint64_t first;		// chunk number of the first entry
		uint64_t n;		// number of entries
		uint64_t glast;		// news server's last number seen
	};
	struct SyncEnt {
		uint64_t time;		// last full synchronization, 0 = never
					// (with SYNC_RETRY: a retry entry)
		uint64_t through;	// synchronized up to this number
	};
	/*
	 * A retry entry (see CNewsgroup::retry_pause): the time it was
	 * written, with this bit set, which no real time reaches (nvtime_t
	 * has 32 or 64 bits; the field has 64 on every build). It counts
	 * only for the reader's retry pause, not for the group timeout.
	 * Versions before it read such a time as one still to come, which
	 * they take as stale (the clock was put back): the chunk is
	 * synchronized again. Except on a 32-bit build: when the group's
	 * last number went down, an older version stores the entry again
	 * through its 32-bit time (setsize), which drops the bit, and the
	 * entry then counts as a whole synchronization of that time. After
	 * going back to an older version there, entries are right again
	 * within one group timeout.
	 */
	static const uint64_t SYNC_RETRY = 1ULL << 62;
	static bool is_retry(const SyncEnt & e) {
		return (e.time & SYNC_RETRY) != 0;
	}
	// the time an entry was written (0 = never), without the marker
	static uint64_t stamp_time(const SyncEnt & e) {
		return e.time & ~SYNC_RETRY;
	}
	SyncHdr *synchdr(void);
	// The entries follow the header directly (h->n of them).
	static SyncEnt *syncents(SyncHdr * h) {
		return (SyncEnt *) ((char *) h + sizeof(SyncHdr));
	}
	int getsync(artnum_t c, SyncEnt * e);
	// (time is the whole field, SYNC_RETRY included: not an nvtime_t,
	// which has 32 bits on some builds)
	void setsync(artnum_t c, uint64_t time, artnum_t through);
	artnum_t knownlast(void);
	void setknownlast(artnum_t l);
	void freerange(unsigned long f, unsigned long l);
	void resize_index(unsigned long f, unsigned long l);
	void clearindex(void);
	artnum_t cover(artnum_t f, artnum_t l);
	int clamp(artnum_t * f, artnum_t * l);

	// fn = <group's spool directory>/.art<nbr>. The constructor leaves
	// room for it, so the exception can't happen in practice.
	void artfile(char *fn, size_t size, artnum_t nbr) const {
		if (snprintf(fn, size, "%s/.art%llu", _SpoolDirectory,
			     (unsigned long long) nbr) >=
		    (int) size)
			throw NSError("article file name too long",
				      ERROR_LOCATION);
	}
  public:
	NVNewsgroup(OverviewFmt * fmt, const char *spooldir,
				const char *name)
	: Newsgroup(fmt, name), NVArray(), _gfirst(1), _glast(0), _ghave(0)
	{
		char fn[MAXPATHLEN];
		if (!spool_group_name(name)) {
			slog.p(Logger::Notice) << "group name " << name
				<< " can't be a spool directory: no such group\n";
			throw NoSuchGroupError("group name not usable",
					       ERROR_LOCATION);
		}
		const char *dir = group2dir(name);
		// Leave room for "/.art" and the longest article number, so
		// that every file name below the directory fits.
		if (!dir || snprintf(_SpoolDirectory, sizeof(_SpoolDirectory),
				     "%s/%s", spooldir, dir) >=
		    (int) sizeof(_SpoolDirectory) - 32) {
			slog.p(Logger::Error) << "spool path for group "
				<< name << " is too long\n";
			throw NoSuchGroupError("spool path too long",
					       ERROR_LOCATION);
		}
		mkpdir(_SpoolDirectory, 0755);
		if (snprintf(fn, sizeof(fn), "%s/.db", _SpoolDirectory) >=
		    (int) sizeof(fn))
			throw NoSuchGroupError("spool path too long",
					       ERROR_LOCATION);
		try {
			NVArray::open(fn);
		}
		catch(const SystemError & e) {
			// newscacheclean removes the database of a group,
			// then its directory: that can happen right after
			// mkpdir, and the client got "403" for the command.
			// Once more is enough, its rmdir is done.
			if (e._errno != ENOENT)
				throw;
			mkpdir(_SpoolDirectory, 0755);
			NVArray::open(fn);
		}
	}

#ifdef ENABLE_ASSERTIONS
	virtual void testdb(void);
#endif
	// An offline session needs the currently named database to read
	// the bodies and records that other sessions have cached there.
	bool needs_reopen(bool reselect) override { return !is_named_file(true); }
	// The group's range once setsize was called (the server side),
	// else the range of the spool's index (newscacheclean).
	virtual void getsize(artnum_t *f, artnum_t *l) {
		*f = firstnbr();
		*l = lastnbr();
	}
	virtual void setsize(artnum_t f, artnum_t l);
	virtual artnum_t firstnbr() {
		return _ghave ? _gfirst : arrfst;
	}
	virtual artnum_t lastnbr() {
		return _ghave ? _glast : arrlst;
	}
	// The spool index's range as the file has it now (newscacheclean,
	// which opens the group before it reads the directory).
	void spoolrange(artnum_t *f, artnum_t *l) {
		NVLock guard(*this, NVcontainer::ShrdLock);
		*f = arrfst;
		*l = arrlst;
	}
	virtual int hasrecord(artnum_t i) {
		// The spool's index is an unsigned long (32 bits on 32-bit
		// systems); setsize refuses numbers above that.
		return i <= ULONG_MAX && NVArray::has_element(i);
	}

	virtual Article *getarticle(artnum_t nbr);
	// What the array or the article's file holds, found under the caller's
	// shared lock (see getarticle).
	struct stored_copy {
		Article *art;		// the copy found, NULL when there is none
		bool from_spool;	// art comes from the spool
		bool cut_off;		// art is a cut-off file: keep it and
					// serve it if the article cannot be
					// fetched (it may be the only copy)
		std::string cut_off_fn;	// that file's name, for the warning
		stored_copy():art(NULL), from_spool(false), cut_off(false) {
		}
	};
	// Whether article nbr has to be fetched from the news server; got is
	// what the spool holds for it. Called with the shared lock held.
	bool lookup_stored(artnum_t nbr, stored_copy & got);
	// Whether the spool holds article nbr itself (not just its overview
	// record), so getarticle needs no news server.
	bool spooled(artnum_t nbr);
	virtual void freearticle(Article * artp) {
		delete artp;
	}
	virtual void setarticle(Article * art);
	void storearticle(Article * art);
	virtual void prefetchGroup(int lockgrp = 1) {
	}
	virtual void prefetchOverview(void) {
	}

	virtual const char *getover(artnum_t nbr);
	// Check a history location against this group's stored record. Remove
	// a stale location while the same group is still locked.
	bool history_over(const char *id, artnum_t nbr, std::string &over);
	virtual void setover(const std::string & over);
	virtual void printover(std::ostream & os, artnum_t nbr) {
		NVLock guard(*this, NVcontainer::ShrdLock);
		sprintover(os, nbr);
	}
	virtual artnum_t readoverdb(std::istream & is, ReplyBudget &budget,
				    artnum_t first, artnum_t last);
	virtual void printoverdb(std::ostream & os, artnum_t f =
				 0, artnum_t l = ARTNUM_MAX) {
		printoverdb_stored(os, f, l, NULL);
	}
	virtual void printheaderdb(std::ostream & os, const char *header,
				   artnum_t f = 0, artnum_t l =
				   ARTNUM_MAX, const char *pat = NULL) {
		printheaderdb_stored(os, header, f, l, pat, NULL);
	}

	virtual void printlistgroup(std::ostream & os, artnum_t f =
				    0, artnum_t l = ARTNUM_MAX) {
		printlistgroup_stored(os, f, l, NULL);
	}

  protected:
	/*
	 * The three above. Numbers of [f,l] below the index are skipped
	 * (what the spool has, from the index's first number on), unless
	 * gap_last is given: then printing stops at the first such number
	 * and returns it, with *gap_last the last one below the index (at
	 * most l), so that the caller can get them elsewhere and go on
	 * after it. The index can move up while the records are printed
	 * chunk by chunk (another session's cover()). 0: [f,l] is done.
	 */
	artnum_t printoverdb_stored(std::ostream & os, artnum_t f, artnum_t l,
				    artnum_t * gap_last);
	artnum_t printheaderdb_stored(std::ostream & os, const char *header,
				      artnum_t f, artnum_t l, const char *pat,
				      artnum_t * gap_last);
	artnum_t printlistgroup_stored(std::ostream & os, artnum_t f,
				       artnum_t l, artnum_t * gap_last);
};


/* No Iterator needed at this point, because the Newsgroup iterator 
 * may also be used for a NVNewsgroup 
 */

#endif

/*
 * Local Variables:
 * mode: c++
 * tab-width: 4
 * c-basic-offset: 4
 * End:
 */
