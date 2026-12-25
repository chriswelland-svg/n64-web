// Runs one N64 game with no screen attached. The server starts one of these per game being played.
//
// It loads the emulator core, draws on the graphics card through EGL (or on the processor when
// there's no card), and writes compressed video and sound to stdout. Buttons, the ROM and saves
// come in on stdin, so neither the ROM nor a save touches a disk here.
//
// Both directions use the same framing: one byte for the type, four for the length, then the data.
// Numbers are little-endian. server/player.go is the other end.
#define _GNU_SOURCE
#include <EGL/egl.h>
#include <EGL/eglext.h>
#include <GL/gl.h>
#include <GL/glext.h>
#include <dlfcn.h>
#include <errno.h>
#include <fcntl.h>
#include <libyuv.h>
#include <opus/opus.h>
#include <pthread.h>
#include <speex/speex_resampler.h>
#include <stdarg.h>
#include <stdbool.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <time.h>
#include <unistd.h>
#include <vpx/vp8cx.h>
#include <vpx/vpx_encoder.h>

#include "libretro.h"

// ---- Talking to the server ---------------------------------------------------------------------

static int out_fd;
static pthread_mutex_t out_lock = PTHREAD_MUTEX_INITIALIZER;

static void write_all(const void *data, size_t size) {
  const uint8_t *p = data;
  while (size) {
    ssize_t n = write(out_fd, p, size);
    if (n < 0 && errno == EINTR) continue;
    if (n <= 0) _exit(1); // the server has gone
    p += n;
    size -= n;
  }
}

static void send_parts(char type, const void *head, uint32_t head_size, const void *body, uint32_t body_size) {
  uint8_t frame[5] = {type};
  uint32_t size = head_size + body_size;
  memcpy(frame + 1, &size, 4);
  pthread_mutex_lock(&out_lock);
  write_all(frame, 5);
  write_all(head, head_size);
  write_all(body, body_size);
  pthread_mutex_unlock(&out_lock);
}

static void fail(const char *format, ...) {
  char text[300];
  va_list args;
  va_start(args, format);
  vsnprintf(text, sizeof text, format, args);
  va_end(args);
  send_parts('E', text, strlen(text), "", 0);
  _exit(1);
}

static uint64_t now_us(void) {
  struct timespec t;
  clock_gettime(CLOCK_MONOTONIC, &t);
  return t.tv_sec * 1000000ull + t.tv_nsec / 1000;
}

struct pad {
  uint16_t buttons; // bit n is RETRO_DEVICE_ID_JOYPAD n
  int8_t x, y;      // right and down are positive
};

struct command {
  char type;
  uint32_t size;
  uint8_t *data;
  struct command *next;
};

static pthread_mutex_t in_lock = PTHREAD_MUTEX_INITIALIZER;
static pthread_cond_t in_ready = PTHREAD_COND_INITIALIZER;
static struct command *first_command, **last_command = &first_command;
static struct pad pads[4], frame_pads[4];
static volatile bool want_key_frame = true;
static volatile uint32_t video_kbps;

static bool read_all(void *data, size_t size) {
  uint8_t *p = data;
  while (size) {
    ssize_t n = read(0, p, size);
    if (n < 0 && errno == EINTR) continue;
    if (n <= 0) return false;
    p += n;
    size -= n;
  }
  return true;
}

static void push(struct command *c) {
  pthread_mutex_lock(&in_lock);
  *last_command = c;
  last_command = &c->next;
  pthread_cond_signal(&in_ready);
  pthread_mutex_unlock(&in_lock);
}

static void *read_commands(void *unused) {
  (void)unused;
  uint8_t head[5];
  while (read_all(head, 5)) {
    struct command *c = calloc(1, sizeof *c);
    c->type = head[0];
    memcpy(&c->size, head + 1, 4);
    c->data = malloc(c->size + 1);
    if (!c->data || !read_all(c->data, c->size)) break;
    bool handled = true;
    if (c->type == 'I' && c->size == sizeof pads) {
      pthread_mutex_lock(&in_lock);
      memcpy(pads, c->data, sizeof pads);
      pthread_mutex_unlock(&in_lock);
    } else if (c->type == 'K') {
      want_key_frame = true;
    } else if (c->type == 'B' && c->size == 4) {
      uint32_t kbps;
      memcpy(&kbps, c->data, 4);
      video_kbps = kbps;
    } else {
      handled = false;
    }
    if (handled) {
      free(c->data);
      free(c);
    } else {
      push(c);
    }
  }
  struct command *quit = calloc(1, sizeof *quit);
  quit->type = 'Q';
  push(quit);
  return NULL;
}

static struct command *pop(bool wait) {
  pthread_mutex_lock(&in_lock);
  while (wait && !first_command) pthread_cond_wait(&in_ready, &in_lock);
  struct command *c = first_command;
  if (c && !(first_command = c->next)) last_command = &first_command;
  pthread_mutex_unlock(&in_lock);
  return c;
}

// ---- Graphics ----------------------------------------------------------------------------------

static struct retro_hw_render_callback hw;
static unsigned width, height;
static GLuint framebuffer;
static char renderer[200], found_cards[1500]; // the second is a line for each card, for people to read

#define GL_FUNCTIONS(X) \
  X(PFNGLGENFRAMEBUFFERSPROC, glGenFramebuffers) \
  X(PFNGLBINDFRAMEBUFFERPROC, glBindFramebuffer) \
  X(PFNGLFRAMEBUFFERTEXTURE2DPROC, glFramebufferTexture2D) \
  X(PFNGLGENRENDERBUFFERSPROC, glGenRenderbuffers) \
  X(PFNGLBINDRENDERBUFFERPROC, glBindRenderbuffer) \
  X(PFNGLRENDERBUFFERSTORAGEPROC, glRenderbufferStorage) \
  X(PFNGLFRAMEBUFFERRENDERBUFFERPROC, glFramebufferRenderbuffer) \
  X(PFNGLCHECKFRAMEBUFFERSTATUSPROC, glCheckFramebufferStatus) \
  X(PFNGLBINDBUFFERPROC, glBindBuffer)
#define X(type, name) static type p_##name;
GL_FUNCTIONS(X)
#undef X

static EGLint open_error;

static bool open_device(EGLDeviceEXT device) {
  PFNEGLGETPLATFORMDISPLAYEXTPROC get_display = (void *)eglGetProcAddress("eglGetPlatformDisplayEXT");
  EGLDisplay display = get_display ? get_display(EGL_PLATFORM_DEVICE_EXT, device, NULL) : EGL_NO_DISPLAY;
  if (display == EGL_NO_DISPLAY || !eglInitialize(display, NULL, NULL)) {
    open_error = eglGetError();
    return false;
  }
  EGLConfig config;
  EGLint found = 0;
  const EGLint want[] = {EGL_SURFACE_TYPE, 0, EGL_RENDERABLE_TYPE, EGL_OPENGL_BIT, EGL_NONE};
  const EGLint core[] = {EGL_CONTEXT_MAJOR_VERSION, 3, EGL_CONTEXT_MINOR_VERSION, 3,
                         EGL_CONTEXT_OPENGL_PROFILE_MASK, EGL_CONTEXT_OPENGL_CORE_PROFILE_BIT, EGL_NONE};
  const EGLint any[] = {EGL_NONE};
  if (eglBindAPI(EGL_OPENGL_API) && eglChooseConfig(display, want, &config, 1, &found) && found) {
    bool wants_core = hw.context_type == RETRO_HW_CONTEXT_OPENGL_CORE;
    EGLContext context = eglCreateContext(display, config, EGL_NO_CONTEXT, wants_core ? core : any);
    if (context != EGL_NO_CONTEXT && eglMakeCurrent(display, EGL_NO_SURFACE, EGL_NO_SURFACE, context)) return true;
  }
  open_error = eglGetError();
  eglTerminate(display);
  return false;
}

struct card {
  EGLDeviceEXT device;
  const char *maker; // amd, nvidia, intel, software or unknown
  char node[64];     // such as /dev/dri/renderD129
  int rank;          // lowest is tried first
};

static void describe_card(struct card *card, const char *wanted) {
  PFNEGLQUERYDEVICESTRINGEXTPROC describe = (void *)eglGetProcAddress("eglQueryDeviceStringEXT");
  const char *about = describe(card->device, EGL_EXTENSIONS);
  if (!about) about = "";
  // The render node, because it may be the only one the container was given.
  const char *node = NULL;
  if (strstr(about, "EGL_EXT_device_drm_render_node")) node = describe(card->device, EGL_DRM_RENDER_NODE_FILE_EXT);
  if ((!node || !*node) && strstr(about, "EGL_EXT_device_drm")) node = describe(card->device, EGL_DRM_DEVICE_FILE_EXT);
  snprintf(card->node, sizeof card->node, "%s", node ? node : "");
  card->maker = "unknown";
  if (strstr(about, "EGL_MESA_device_software")) {
    card->maker = "software";
  } else if (strstr(about, "EGL_NV_device_cuda")) {
    card->maker = "nvidia";
  } else if (node && strrchr(node, '/')) {
    char path[128];
    unsigned id = 0;
    snprintf(path, sizeof path, "/sys/class/drm/%s/device/vendor", strrchr(node, '/') + 1);
    FILE *file = fopen(path, "r");
    if (file) {
      if (fscanf(file, "%x", &id) != 1) id = 0;
      fclose(file);
    }
    card->maker = id == 0x1002 ? "amd" : id == 0x10de ? "nvidia" : id == 0x8086 ? "intel" : "unknown";
  }
  // Intel graphics are usually the ones built into the processor, so a separate card goes first.
  bool software = !strcmp(card->maker, "software"), intel = !strcmp(card->maker, "intel");
  card->rank = software ? 3 : intel ? 2 : !strcmp(card->maker, "unknown") ? 1 : 0;
  if (!strcmp(wanted, card->maker) || (*card->node && !strcmp(wanted, card->node)) || (software && !strcmp(wanted, "off"))) card->rank = -1;
}

static const char *why_not(const struct card *card) {
  static char text[120];
  int file = *card->node ? open(card->node, O_RDWR | O_CLOEXEC) : -1;
  if (*card->node && file < 0) {
    snprintf(text, sizeof text, "couldn't be opened: %s", strerror(errno));
  } else {
    snprintf(text, sizeof text, "its driver didn't start (EGL error 0x%x)", open_error);
  }
  if (file >= 0) close(file);
  return text;
}

static void open_graphics(void) {
  PFNEGLQUERYDEVICESEXTPROC query = (void *)eglGetProcAddress("eglQueryDevicesEXT");
  PFNEGLQUERYDEVICESTRINGEXTPROC describe = (void *)eglGetProcAddress("eglQueryDeviceStringEXT");
  EGLDeviceEXT devices[16];
  EGLint count = 0;
  if (!query || !describe || !query(16, devices, &count)) fail("No graphics driver is available.");
  const char *wanted = getenv("GPU") ? getenv("GPU") : "";
  struct card cards[16];
  for (int i = 0; i < count; i++) {
    cards[i].device = devices[i];
    describe_card(&cards[i], wanted);
  }
  bool opened = false;
  for (int rank = -1; rank <= 3; rank++) {
    for (int i = 0; i < count; i++) {
      if (cards[i].rank != rank) continue;
      const char *result = "not needed";
      if (!opened) {
        opened = open_device(cards[i].device);
        result = opened ? "in use" : why_not(&cards[i]);
      }
      size_t used = strlen(found_cards);
      snprintf(found_cards + used, sizeof found_cards - used, "\n%s%s%s: %s", cards[i].maker, *cards[i].node ? " " : "", cards[i].node, result);
    }
  }
  if (!opened) fail("The graphics card couldn't be opened, and neither could the software fallback.");
#define X(type, name) p_##name = (type)eglGetProcAddress(#name);
  GL_FUNCTIONS(X)
#undef X
  snprintf(renderer, sizeof renderer, "%s", (const char *)glGetString(GL_RENDERER));

  GLuint texture, depth;
  glGenTextures(1, &texture);
  glBindTexture(GL_TEXTURE_2D, texture);
  glTexImage2D(GL_TEXTURE_2D, 0, GL_RGBA8, width, height, 0, GL_RGBA, GL_UNSIGNED_BYTE, NULL);
  glTexParameteri(GL_TEXTURE_2D, GL_TEXTURE_MIN_FILTER, GL_LINEAR);
  glBindTexture(GL_TEXTURE_2D, 0);
  p_glGenRenderbuffers(1, &depth);
  p_glBindRenderbuffer(GL_RENDERBUFFER, depth);
  p_glRenderbufferStorage(GL_RENDERBUFFER, GL_DEPTH24_STENCIL8, width, height);
  p_glGenFramebuffers(1, &framebuffer);
  p_glBindFramebuffer(GL_FRAMEBUFFER, framebuffer);
  p_glFramebufferTexture2D(GL_FRAMEBUFFER, GL_COLOR_ATTACHMENT0, GL_TEXTURE_2D, texture, 0);
  p_glFramebufferRenderbuffer(GL_FRAMEBUFFER, GL_DEPTH_STENCIL_ATTACHMENT, GL_RENDERBUFFER, depth);
  if (p_glCheckFramebufferStatus(GL_FRAMEBUFFER) != GL_FRAMEBUFFER_COMPLETE) fail("The graphics card refused the picture size.");
}

static uintptr_t current_framebuffer(void) { return framebuffer; }

// ---- Video -------------------------------------------------------------------------------------

// The emulator fills one picture while the encoder compresses the other. If the encoder falls
// behind, pictures are skipped rather than queued: late is worse than missing.
static pthread_mutex_t video_lock = PTHREAD_MUTEX_INITIALIZER;
static pthread_cond_t video_ready = PTHREAD_COND_INITIALIZER;
static uint8_t *pixels, *next_picture, *encoding_picture;
static uint64_t next_time;
static bool have_picture;

static size_t picture_size(void) { return width * height * 3 / 2; }

static void video_refresh(const void *data, unsigned w, unsigned h, size_t pitch) {
  (void)pitch;
  if (data != RETRO_HW_FRAME_BUFFER_VALID || w > width || h > height) return;
  p_glBindFramebuffer(GL_READ_FRAMEBUFFER, framebuffer);
  p_glBindBuffer(GL_PIXEL_PACK_BUFFER, 0);
  glPixelStorei(GL_PACK_ALIGNMENT, 4);
  glPixelStorei(GL_PACK_ROW_LENGTH, 0);
  glReadPixels(0, 0, w, h, GL_RGBA, GL_UNSIGNED_BYTE, pixels);
  pthread_mutex_lock(&video_lock);
  uint8_t *y = next_picture, *u = y + width * height, *v = u + width * height / 4;
  // OpenGL's rows run bottom to top; a negative height turns them over.
  ABGRToI420(pixels, w * 4, y, width, u, width / 2, v, width / 2, w, -(int)h);
  next_time = now_us();
  have_picture = true;
  pthread_cond_signal(&video_ready);
  pthread_mutex_unlock(&video_lock);
}

static _Noreturn void *encode_video(void *unused) {
  (void)unused;
  vpx_codec_ctx_t codec;
  vpx_codec_enc_cfg_t config;
  vpx_codec_enc_config_default(vpx_codec_vp8_cx(), &config, 0);
  uint32_t kbps = video_kbps;
  config.g_w = width;
  config.g_h = height;
  config.g_timebase = (vpx_rational_t){1, 1000000};
  config.g_threads = width > 640 ? 4 : 2;
  config.g_lag_in_frames = 0;
  config.g_error_resilient = VPX_ERROR_RESILIENT_DEFAULT;
  config.rc_end_usage = VPX_CBR;
  config.rc_target_bitrate = kbps;
  config.rc_min_quantizer = 4;
  config.rc_max_quantizer = 52;
  config.rc_undershoot_pct = 100;
  config.rc_overshoot_pct = 15;
  config.rc_buf_initial_sz = 300;
  config.rc_buf_optimal_sz = 400;
  config.rc_buf_sz = 600;
  config.kf_mode = VPX_KF_DISABLED; // only when the browser asks for one
  if (vpx_codec_enc_init(&codec, vpx_codec_vp8_cx(), &config, 0)) fail("The video encoder didn't start.");
  vpx_codec_control(&codec, VP8E_SET_CPUUSED, -10);
  vpx_codec_control(&codec, VP8E_SET_TOKEN_PARTITIONS, VP8_FOUR_TOKENPARTITION);
  vpx_codec_control(&codec, VP8E_SET_STATIC_THRESHOLD, 1);
  vpx_codec_control(&codec, VP8E_SET_MAX_INTRA_BITRATE_PCT, 900);
  uint64_t last = 0;
  for (;;) {
    pthread_mutex_lock(&video_lock);
    while (!have_picture && !(want_key_frame && last)) {
      struct timespec soon;
      clock_gettime(CLOCK_REALTIME, &soon);
      soon.tv_nsec += 50000000;
      if (soon.tv_nsec >= 1000000000) soon.tv_sec++, soon.tv_nsec -= 1000000000;
      pthread_cond_timedwait(&video_ready, &video_lock, &soon);
    }
    uint64_t time;
    if (have_picture) {
      uint8_t *t = encoding_picture;
      encoding_picture = next_picture;
      next_picture = t;
      time = next_time;
      have_picture = false;
    } else {
      time = now_us(); // paused, but someone needs a picture: send the last one again
    }
    pthread_mutex_unlock(&video_lock);
    if (time <= last) time = last + 1;
    if (kbps != video_kbps) {
      config.rc_target_bitrate = kbps = video_kbps;
      vpx_codec_enc_config_set(&codec, &config);
    }
    vpx_image_t image;
    vpx_img_wrap(&image, VPX_IMG_FMT_I420, width, height, 1, encoding_picture);
    vpx_enc_frame_flags_t flags = want_key_frame ? VPX_EFLAG_FORCE_KF : 0;
    want_key_frame = false;
    unsigned long duration = last && time - last < 100000 ? time - last : 16667;
    if (vpx_codec_encode(&codec, &image, time, duration, flags, VPX_DL_REALTIME)) continue;
    last = time;
    vpx_codec_iter_t iter = NULL;
    const vpx_codec_cx_pkt_t *packet;
    while ((packet = vpx_codec_get_cx_data(&codec, &iter))) {
      if (packet->kind == VPX_CODEC_CX_FRAME_PKT)
        send_parts('V', &time, 8, packet->data.frame.buf, packet->data.frame.sz);
    }
  }
}

// ---- Sound -------------------------------------------------------------------------------------

#define OPUS_FRAME 480 // 10 ms at 48 kHz
static SpeexResamplerState *resampler;
static OpusEncoder *opus;
static int16_t sound[48000 * 2];
static uint32_t sound_frames;

static size_t audio_batch(const int16_t *data, size_t frames) {
  uint32_t in = frames, room = 48000 - sound_frames;
  speex_resampler_process_interleaved_int(resampler, data, &in, sound + sound_frames * 2, &room);
  sound_frames += room;
  uint32_t used = 0;
  while (sound_frames - used >= OPUS_FRAME) {
    uint8_t packet[1000];
    int size = opus_encode(opus, sound + used * 2, OPUS_FRAME, packet, sizeof packet);
    if (size > 0) send_parts('A', packet, size, "", 0);
    used += OPUS_FRAME;
  }
  sound_frames -= used;
  memmove(sound, sound + used * 2, sound_frames * 4);
  return frames;
}

static void audio_sample(int16_t left, int16_t right) {
  int16_t both[2] = {left, right};
  audio_batch(both, 1);
}

static void open_sound(double rate) {
  int error;
  resampler = speex_resampler_init(2, (uint32_t)(rate + .5), 48000, 5, &error);
  opus = opus_encoder_create(48000, 2, OPUS_APPLICATION_RESTRICTED_LOWDELAY, &error);
  if (!resampler || !opus) fail("The sound encoder didn't start.");
  opus_encoder_ctl(opus, OPUS_SET_BITRATE(128000));
  opus_encoder_ctl(opus, OPUS_SET_INBAND_FEC(0));
}

// ---- What the core asks of us ------------------------------------------------------------------

static char screen_size[24];

static void log_line(enum retro_log_level level, const char *format, ...) {
  if (level < RETRO_LOG_WARN) return;
  va_list args;
  va_start(args, format);
  vfprintf(stderr, format, args);
  va_end(args);
}

static const char *option(const char *key) {
  static const char *const options[][2] = {
      {"mupen64plus-rdp-plugin", "gliden64"},
      {"mupen64plus-rsp-plugin", "hle"},
      {"mupen64plus-cpucore", "dynamic_recompiler"},
      {"mupen64plus-aspect", "4:3"},
      {"mupen64plus-ThreadedRenderer", "False"},
      {"mupen64plus-pak1", "memory"},
      {"mupen64plus-pak2", "none"},
      {"mupen64plus-pak3", "none"},
      {"mupen64plus-pak4", "none"},
      {"mupen64plus-alt-map", "False"},
  };
  if (!strcmp(key, "mupen64plus-43screensize")) return screen_size;
  for (size_t i = 0; i < sizeof options / sizeof *options; i++)
    if (!strcmp(key, options[i][0])) return options[i][1];
  return NULL;
}

// Every option the core has no answer for takes the default from its own list.
static struct { char *key, *value; } defaults[200];
static size_t default_count;

static void remember_default(const char *key, const char *value) {
  if (key && value && default_count < 200) {
    defaults[default_count].key = strdup(key);
    defaults[default_count++].value = strdup(value);
  }
}

static bool environment(unsigned command, void *data) {
  switch (command) {
    case RETRO_ENVIRONMENT_SET_HW_RENDER: {
      struct retro_hw_render_callback *want = data;
      if (want->context_type != RETRO_HW_CONTEXT_OPENGL && want->context_type != RETRO_HW_CONTEXT_OPENGL_CORE) return false;
      want->get_current_framebuffer = current_framebuffer;
      want->get_proc_address = (retro_hw_get_proc_address_t)eglGetProcAddress;
      hw = *want;
      return true;
    }
    case RETRO_ENVIRONMENT_GET_VARIABLE: {
      struct retro_variable *variable = data;
      variable->value = option(variable->key);
      for (size_t i = 0; i < default_count && !variable->value; i++)
        if (!strcmp(variable->key, defaults[i].key)) variable->value = defaults[i].value;
      return variable->value != NULL;
    }
    case RETRO_ENVIRONMENT_GET_VARIABLE_UPDATE:
      *(bool *)data = false;
      return true;
    case RETRO_ENVIRONMENT_GET_CORE_OPTIONS_VERSION:
      *(unsigned *)data = 2;
      return true;
    case RETRO_ENVIRONMENT_SET_CORE_OPTIONS_V2_INTL:
      data = ((struct retro_core_options_v2_intl *)data)->us;
      // fall through
    case RETRO_ENVIRONMENT_SET_CORE_OPTIONS_V2:
      for (struct retro_core_option_v2_definition *d = ((struct retro_core_options_v2 *)data)->definitions; d->key; d++)
        remember_default(d->key, d->default_value ? d->default_value : d->values[0].value);
      return true;
    case RETRO_ENVIRONMENT_GET_SYSTEM_DIRECTORY:
    case RETRO_ENVIRONMENT_GET_SAVE_DIRECTORY:
      *(const char **)data = "/tmp";
      return true;
    case RETRO_ENVIRONMENT_GET_LOG_INTERFACE:
      ((struct retro_log_callback *)data)->log = log_line;
      return true;
    case RETRO_ENVIRONMENT_GET_CAN_DUPE:
      *(bool *)data = true;
      return true;
    case RETRO_ENVIRONMENT_SET_PIXEL_FORMAT:
    case RETRO_ENVIRONMENT_GET_INPUT_BITMASKS:
      return true;
  }
  return false;
}

static void input_poll(void) {
  pthread_mutex_lock(&in_lock);
  memcpy(frame_pads, pads, sizeof pads);
  pthread_mutex_unlock(&in_lock);
}

static int16_t input_state(unsigned port, unsigned device, unsigned index, unsigned id) {
  if (port > 3) return 0;
  const struct pad *pad = &frame_pads[port];
  if (device == RETRO_DEVICE_JOYPAD) {
    if (id == RETRO_DEVICE_ID_JOYPAD_MASK) return (int16_t)pad->buttons;
    return id < 16 && pad->buttons >> id & 1;
  }
  if (device == RETRO_DEVICE_ANALOG && index == RETRO_DEVICE_INDEX_ANALOG_LEFT)
    return (id == RETRO_DEVICE_ID_ANALOG_X ? pad->x : pad->y) * 258;
  return 0;
}

// ---- Running the game --------------------------------------------------------------------------

#define CORE(X) \
  X(retro_set_environment) X(retro_set_video_refresh) X(retro_set_audio_sample) X(retro_set_audio_sample_batch) \
  X(retro_set_input_poll) X(retro_set_input_state) X(retro_init) X(retro_load_game) X(retro_get_system_av_info) \
  X(retro_run) X(retro_serialize_size) X(retro_serialize) X(retro_unserialize) \
  X(retro_get_memory_data) X(retro_get_memory_size) X(retro_set_controller_port_device)
#define X(name) static __typeof__(name) *core_##name;
CORE(X)
#undef X

static uint8_t *save_seen;

static void check_save(void) {
  size_t size = core_retro_get_memory_size(RETRO_MEMORY_SAVE_RAM);
  const uint8_t *save = core_retro_get_memory_data(RETRO_MEMORY_SAVE_RAM);
  if (!memcmp(save, save_seen, size)) return;
  memcpy(save_seen, save, size);
  send_parts('S', save_seen, size, "", 0);
}

int main(int argc, char **argv) {
  bool probe = argc == 2 && !strcmp(argv[1], "probe");
  if (argc != 5 && !probe) return fprintf(stderr, "usage: player CORE WIDTH HEIGHT KBPS, or player probe\n"), 2;
  // The core and drivers print to stdout now and then, so keep the real one for ourselves.
  out_fd = dup(1);
  dup2(2, 1);
  if (probe) { // say what games would be drawn on
    width = height = 64;
    hw.context_type = RETRO_HW_CONTEXT_OPENGL_CORE;
    open_graphics();
    send_parts('I', renderer, strlen(renderer), found_cards, strlen(found_cards));
    return 0;
  }
  width = atoi(argv[2]);
  height = atoi(argv[3]);
  video_kbps = atoi(argv[4]);
  snprintf(screen_size, sizeof screen_size, "%ux%u", width, height);

  void *library = dlopen(argv[1], RTLD_NOW);
  if (!library) fail("The emulator core didn't load: %s", dlerror());
#define X(name) if (!(core_##name = dlsym(library, #name))) fail("The emulator core has no " #name);
  CORE(X)
#undef X

  pthread_t thread;
  pthread_create(&thread, NULL, read_commands, NULL);
  struct command *rom = NULL, *save = NULL, *c;
  while ((c = pop(true))->type != 'G') {
    if (c->type == 'R') rom = c;
    if (c->type == 'S') save = c;
    if (c->type == 'Q') return 0;
  }
  if (!rom) fail("No ROM arrived.");

  core_retro_set_environment(environment);
  core_retro_set_video_refresh(video_refresh);
  core_retro_set_audio_sample(audio_sample);
  core_retro_set_audio_sample_batch(audio_batch);
  core_retro_set_input_poll(input_poll);
  core_retro_set_input_state(input_state);
  core_retro_init();
  struct retro_game_info game = {.path = "game.z64", .data = rom->data, .size = rom->size};
  if (!core_retro_load_game(&game)) fail("The emulator couldn't open this ROM.");
  free(rom->data);

  size_t save_size = core_retro_get_memory_size(RETRO_MEMORY_SAVE_RAM);
  void *save_memory = core_retro_get_memory_data(RETRO_MEMORY_SAVE_RAM);
  if (save && save->size != save_size) fail("The save is the wrong size.");
  if (save) memcpy(save_memory, save->data, save_size);
  save_seen = malloc(save_size);
  memcpy(save_seen, save_memory, save_size);

  open_graphics();
  struct retro_system_av_info av = {0};
  core_retro_get_system_av_info(&av);
  if (av.geometry.max_width != width || av.geometry.max_height != height) fail("%ux%u isn't a picture size the emulator has.", width, height);
  open_sound(av.timing.sample_rate);
  pixels = malloc(width * height * 4);
  next_picture = calloc(1, picture_size());
  encoding_picture = calloc(1, picture_size());
  hw.context_reset();
  for (int i = 0; i < 4; i++) core_retro_set_controller_port_device(i, RETRO_DEVICE_JOYPAD);
  pthread_create(&thread, NULL, encode_video, NULL);
  send_parts('I', renderer, strlen(renderer), "", 0);

  double step = 1e6 / av.timing.fps, due = now_us();
  bool paused = false;
  unsigned frame = 0;
  for (;;) {
    while ((c = pop(paused))) {
      size_t state_size = core_retro_serialize_size();
      uint8_t ok = 0;
      switch (c->type) {
        case 'P': // pause or carry on
          paused = c->size && c->data[0];
          check_save();
          break;
        case 'Q':
          check_save();
          _exit(0);
        case 'T': { // take a save state
          uint8_t *state = calloc(1, state_size);
          ok = state && core_retro_serialize(state, state_size);
          send_parts('T', &ok, 1, state, ok ? state_size : 0);
          free(state);
          break;
        }
        case 'L': // load a save state
          // The buffer the core gets must be as big as it expects, whatever was sent.
          c->data = realloc(c->data, c->size > state_size ? c->size : state_size);
          ok = c->size == state_size && core_retro_unserialize(c->data, state_size);
          send_parts('L', &ok, 1, "", 0);
          break;
      }
      free(c->data);
      free(c);
      due = now_us();
    }
    core_retro_run();
    if (++frame % 30 == 0) check_save();
    due += step;
    double early = due - now_us();
    if (early > 0) {
      usleep(early);
    } else if (early < -100000) {
      due = now_us(); // too far behind to catch up without a burst
    }
  }
}
