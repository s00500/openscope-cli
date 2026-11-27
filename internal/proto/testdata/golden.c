/* Emits frames produced by the real firmware esp_comm.c, one per line:
 *   <label> <hex bytes of the whole frame>
 * Used as golden vectors for the Go decoder (openscope-cli/internal/proto/testdata). */
#include <stdio.h>
#include <string.h>
#include "esp_comm.h"

static uint8_t tx[8192]; static size_t tx_len;
static void bw(const uint8_t *d, uint16_t n) { memcpy(tx + tx_len, d, n); tx_len += n; }
static void sink(const uint8_t *d, uint16_t n, void *c) { (void)d; (void)n; (void)c; }

static void emit(const char *label) {
    printf("%s ", label);
    for (size_t i = 0; i < tx_len; i++) printf("%02x", tx[i]);
    printf("\n");
    tx_len = 0;
}
static void req(uint8_t cmd, const uint8_t *p, uint16_t n) {
    uint8_t f[300]; f[0] = 0xAA; f[1] = cmd; f[2] = n >> 8; f[3] = n & 0xFF;
    uint8_t c = cmd ^ f[2] ^ f[3];
    for (uint16_t i = 0; i < n; i++) { f[4 + i] = p[i]; c ^= p[i]; }
    f[4 + n] = c;
    esp_comm_route(f, n + 5, 0, sink, 0);
}

static void st(esp_status_snapshot_t *s) {
    s->current_mode = 2; s->battery_pct = 81; s->flags = ESP_STATUS_FLAG_CAPTURE_READY;
    s->battery_mv = 4012; s->uptime_ms = 123456; s->usb_tx_stalls = 3; s->usb_heals = 1;
    s->fw_version = "OpenScope Nov 25 2026 12:00:00";
}
static esp_meter_result_t mt(esp_meter_snapshot_t *m) {
    m->update_count = 4242; m->value = -3.292f; m->raw_bcd = 3292; m->decimal_pos = 3;
    m->result_class = 1; m->flags = ESP_METER_FLAG_NEGATIVE | ESP_METER_FLAG_AUTO; m->submode = 0;
    m->unit_variant = 0; strcpy(m->unit, "V"); strcpy(m->display, "-3.292");
    return ESP_METER_OK;
}
static uint8_t c1[1024], c2[1024];
static esp_wave_result_t wv(uint8_t mask, esp_wave_snapshot_t *w) {
    (void)mask;
    for (int i = 0; i < 1024; i++) { c1[i] = (uint8_t)(128 + ((i % 64) < 32 ? 40 : -40)); c2[i] = (uint8_t)i; }
    memset(w, 0, sizeof(*w));
    w->frame_id = 1000; w->timebase_idx = 0x10; w->timebase_tier = ESP_TIER_MEASURED;
    w->sample_rate_hz = 12490; w->time_ordered = true; w->counts_per_div = 32; w->head_skip = 128;
    w->ch[0].samples = c1; w->ch[0].count = 1024; w->ch[0].vdiv_idx = 6; w->ch[0].vdiv_tier = ESP_TIER_MEASURED; w->ch[0].uv_per_div = 1264486;
    w->ch[1].samples = c2; w->ch[1].count = 1024; w->ch[1].vdiv_idx = 8; w->ch[1].vdiv_tier = ESP_TIER_PROVISIONAL; w->ch[1].uv_per_div = 6586022;
    return ESP_WAVE_OK;
}
static void state(esp_state_writer_t *w) {
    esp_state_put_int(w, ESP_KEY_MODE, 0);
    esp_state_put_int(w, ESP_KEY_FRAME_GEN, 1000);
    esp_state_put_int(w, ESP_KEY_THEME, 1);
    esp_state_put_int(w, ESP_KEY_TIMEBASE, 0x10);
    esp_state_put_int(w, ESP_KEY_TIMEBASE_HW, 0x10);
    esp_state_put_int(w, ESP_KEY_SAMPLE_RATE, 12490);
    esp_state_put_int(w, ESP_KEY_RATE_TIER, 2);
    esp_state_put_int(w, ESP_KEY_COUNTS_PER_DIV, 32);
    esp_state_put_int(w, ESP_KEY_TRIG_LEVEL, -37);
    esp_state_put_int(w, ESP_KEY_TRIG_CODE, 0x56);
    esp_state_put_int(w, ESP_KEY_CH_BASE(0) + ESP_KEY_CH_VDIV, 6);
    esp_state_put_int(w, ESP_KEY_CH_BASE(0) + ESP_KEY_CH_UV_PER_DIV, 1264486);
    esp_state_put_int(w, ESP_KEY_CH_BASE(1) + ESP_KEY_CH_COUPLING, 1);
    esp_state_put_f32(w, ESP_KEY_SG_FREQ, 1234.5f);
    esp_state_put_f32(w, ESP_KEY_SG_OFFSET, -0.25f);
    esp_state_put_int(w, ESP_KEY_CH_BASE(1) + ESP_KEY_CH_POSITION, -39);
    esp_state_put_f32(w, ESP_KEY_CH_BASE(0) + ESP_KEY_CH_ZERO, 44.75f);
    esp_state_put_f32(w, ESP_KEY_TRIG_VOLTS, -1.25f);
}
static esp_apply_result_t ps(uint8_t k, const esp_value_t *v) { (void)k; (void)v; return ESP_APPLY_HW_REFUSED; }

int main(void) {
    esp_comm_init();
    esp_comm_set_block_writer(bw);
    esp_comm_set_status_provider(st);
    esp_comm_set_meter_provider(mt);
    esp_comm_set_waveform_provider(wv);
    esp_comm_set_state_provider(state);
    esp_comm_set_param_setter(ps);
    req(ESP_CMD_PING, 0, 0);            emit("ping");
    req(ESP_CMD_STATUS, 0, 0);          emit("status");
    req(ESP_CMD_GET_METER, 0, 0);       emit("meter");
    { uint8_t m = 3; req(ESP_CMD_GET_WAVEFORM, &m, 1); } emit("waveform_both");
    req(ESP_CMD_GET_STATE, 0, 0);       emit("state");
    { uint8_t q[2] = { ESP_KEY_THEME, 2 }; req(ESP_CMD_SET_PARAM, q, 2); } emit("nak_hw_refused");
    { uint8_t q[2] = { ESP_KEY_MODE, 2 }; req(ESP_CMD_SET_PARAM, q, 2); } emit("nak_read_only");
    req(0x77, 0, 0);                     emit("nak_unknown_cmd");
    return 0;
}
