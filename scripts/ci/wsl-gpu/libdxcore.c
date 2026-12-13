// A stand-in for WSL's libdxcore.so with one NVIDIA adapter, so the real
// nvidia-ctk can generate a WSL CDI spec on a machine without a GPU. Only
// the calls nvidia-ctk makes; layouts from d3dkmthk.h.
#include <string.h>
#include <wchar.h>

// The folder setup.sh fills.
#define STORE L"/usr/lib/wsl/drivers/nv_dispi.inf_amd64_0000000000000000"

struct adapter { unsigned handle, luid[2], sources, move; };
struct enum2 { unsigned n; struct adapter *list; };
struct query { unsigned handle; int type; void *data; unsigned size; };
struct registry {
	int type;
	unsigned flags;
	wchar_t name[260];
	unsigned value_type, adapter, size;
	int status;
	union { unsigned long long q; wchar_t s; } out;
};

int D3DKMTEnumAdapters2(struct enum2 *e) {
	if (e->list) {
		memset(e->list, 0, sizeof *e->list);
		e->list[0].handle = 1;
	}
	e->n = 1;
	return 0;
}

int D3DKMTQueryAdapterInfo(struct query *q) {
	if (q->type == 13) { // driver version: WDDM 3.1
		*(unsigned *)q->data = 3100;
		return 0;
	}
	if (q->type != 48) return -1;
	struct registry *r = q->data; // the driver store path
	if (r->size) memcpy(&r->out.s, STORE, r->size);
	else r->size = wcslen(STORE) * sizeof(wchar_t);
	return 0;
}
