#ifndef _GroupInfo_h_
#define _GroupInfo_h_

#include <iostream>
#include <stddef.h>

#include "artnum.h"
#include "NSError.h"
#include "NVcontainer.h"

/**
 * \class GroupInfo
 * \author Thomas Gschwind
 *
 * Stored as is (getraw/setraw) in the active database, so the members
 * are part of its file format: name last, with no padding before it. The
 * article numbers were unsigned int up to 1.3.21 (file .active); since
 * then they are 64-bit (file .active64, see NVActiveDB::convert_v1).
 *
 * \bug Documentation is missing.
 */
class GroupInfo {
	nvtime_t _ctime;
	nvtime_t _mtime;
	artnum_t _fst, _lst, _n;
	char _flag;
	char _name[512];

  public:
	GroupInfo() {
		init();
	}
	GroupInfo(const char *gd) {
		_name[sizeof(_name) - 1] = '\0';
		set(gd);
	}

	void init() {
		_ctime = _mtime = 0;
		_name[0] = _name[sizeof(_name) - 1] = '\0';
		_flag = 'y';
	}

	// All data-types stored in NVcontainers must have a set- and getraw
	// method
	void setraw(const char *buf, unsigned int bufsz) {
		if (bufsz > rawmaxsize())
			throw Error("GroupInfo(24230): setraw buf too big",
				    ERROR_LOCATION);
		// a record from the file: the name must end in _name
		memset((void *) this, 0, sizeof(*this));
		memcpy((void *) this, buf, bufsz);
		_name[sizeof(_name) - 1] = '\0';
	}

	// Where the name starts in the raw form (getraw/setraw).
	static size_t rawnameoffset(void) {
		return offsetof(GroupInfo, _name);
	}

	// The most a record can hold: without the padding at the end of the
	// object (sizeof(GroupInfo) counts it, setraw refuses it).
	static size_t rawmaxsize(void) {
		return offsetof(GroupInfo, _name) + sizeof(_name);
	}

	void getraw(const char **buf, unsigned int *bufsz) {
		static_assert(offsetof(GroupInfo, _name) ==
			      sizeof(_ctime) + sizeof(_mtime) + sizeof(_fst) +
			      sizeof(_lst) + sizeof(_n) + sizeof(_flag),
			      "GroupInfo is stored as is in the active database");
		*buf = (const char *) this;
		*bufsz = sizeof(_ctime) + sizeof(_mtime) +
		    sizeof(_fst) + sizeof(_lst) + sizeof(_n) +
		    sizeof(_flag) + strlen(_name) + 1;
	}

	void set(const char *gd) {
		const char *p = gd, *e;
		char *q = _name;
		unsigned int i = 0;

		// The name ends at a space or tab (RFC 3977 7.6.3 separates
		// the fields with spaces). Stop at the end too: a line without
		// blanks (from the news server) was read past its end, up to
		// 512 bytes.
		while (i < sizeof(_name) && *p && *p != ' ' && *p != '\t') {
			*q++ = *p++;
			++i;
		}
		if (i == sizeof(_name))
			throw Error("Name of newsgroup too long",
				    ERROR_LOCATION);
		*q = '\0';
		// Any other control byte or DEL in the name refuses the line;
		// it isn't cut or rewritten. ESC went on to the clients of
		// LIST ACTIVE, and a name cut at \v or \r (white space, where
		// the name used to end) was another group's: "a.b\v9 10 1 y"
		// gave a.b the numbers 9 and 10.
		if (!listable_name(_name))
			throw NSError(*_name ? "control byte in the newsgroup name" :
				      "empty newsgroup name", ERROR_LOCATION);

		while (isspace((unsigned char) *p))
			p++;
		if (!parse_artnum(p, &_lst, &e))
			throw NSError("gd not in form name int int flag",
				      ERROR_LOCATION);
		while (isspace((unsigned char) *e))
			e++;
		if (!parse_artnum(e, &_fst, &p))
			throw NSError("gd not in form name int int flag",
				      ERROR_LOCATION);

		// ("0 0" is an empty group too: there is no article 0)
		if (_fst > _lst || _lst == 0)
			_n = 0;
		else
			_n = _lst - _fst + 1;

		while (isspace((unsigned char) *p))
			p++;
		if (*p)
			_flag = *p;
		else
			_flag = 'y';

		nvtime(&_mtime);
	}

	// Whether a group of this name may be listed to clients (LIST
	// ACTIVE, LIST ACTIVE.TIMES, NEWGROUPS): not empty, and no byte
	// below 0x21 and no DEL, which RFC 3977's newsgroup-name doesn't
	// have either (bytes from 0x80 on are UTF-8 and stay).
	static bool listable_name(const char *name) {
		const unsigned char *p = (const unsigned char *) name;

		if (!*p)
			return false;
		for (; *p; p++)
			if (*p < 0x21 || *p == 0x7f)
				return false;
		return true;
	}

	void set(const char *group, artnum_t fst, artnum_t lst, artnum_t n,
		 char fl = 'y') {
		size_t len = strlen(group);
		if (len >= sizeof(_name))
			throw Error("Name of newsgroup too long",
				    ERROR_LOCATION);
		memcpy(_name, group, len + 1);
		setfln(fst, lst, n, fl);
	}

	void setfln(artnum_t first, artnum_t last, artnum_t n,
		    char fl = 'y') {
		nvtime_t tm;
		_fst = first;
		_lst = last;
		_n = n;
		if (fl)
			_flag = fl;
		nvtime(&tm);
		_mtime = tm;
	}
	void setflag(char fl) {
		_flag = fl;
	}

	void setctime(nvtime_t ctime) {
		_ctime = ctime;
	}
	void setmtime(nvtime_t mtime) {
		_mtime = mtime;
	}

	nvtime_t ctime() const {
		return _ctime;
	}
	nvtime_t mtime() const {
		return _mtime;
	}
	const char *name() const {
		return _name;
	}
	artnum_t first() const {
		return _fst;
	}
	artnum_t last() const {
		return _lst;
	}
	artnum_t n() const {
		return _n;
	}
	char flags() const {
		return _flag;
	}

	friend std::ostream & operator <<(std::ostream & os,
									  const GroupInfo & gd) {
		os << gd._name << ' ' << gd._lst << ' ' << gd.
		    _fst << ' ' << gd._flag;
		return os;
	}
};

#endif

/*
 * Local Variables:
 * mode: c++
 * tab-width: 4
 * c-basic-offset: 4
 * End:
 */
