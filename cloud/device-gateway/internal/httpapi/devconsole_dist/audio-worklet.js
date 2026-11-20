// Mirrors the proven Agent dev-console capture contract: 100 ms frames of
// 16 kHz mono signed PCM16. The browser is a virtual device; Gateway still
// owns the real AIUI session and Agent StreamAudio boundary.
class PCM16Worklet extends AudioWorkletProcessor {
  constructor() {
    super();
    this.ratio = sampleRate / 16000;
    this.cursor = 0;
    this.frame = new Int16Array(1600);
    this.position = 0;
  }

  process(inputs) {
    const input = inputs[0] && inputs[0][0];
    if (!input || input.length === 0) return true;
    let index = this.cursor;
    while (index < input.length) {
      const sample = Math.max(-1, Math.min(1, input[Math.floor(index)] || 0));
      this.frame[this.position++] = sample < 0 ? sample * 0x8000 : sample * 0x7fff;
      if (this.position === this.frame.length) {
        const packet = this.frame.buffer.slice(0);
        this.port.postMessage(packet, [packet]);
        this.frame = new Int16Array(1600);
        this.position = 0;
      }
      index += this.ratio;
    }
    this.cursor = index - input.length;
    return true;
  }
}

registerProcessor("pcm16", PCM16Worklet);
