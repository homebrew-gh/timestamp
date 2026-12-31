import { defaultTimezone } from '../env'
import { storeJson } from '../fileModels/store.json'
import { sdk } from '../sdk'

const { InputSpec, Value } = sdk

export const configureSettings = sdk.Action.withInput(
  'configure-settings',

  async () => ({
    name: 'Configure TimeStamp',
    description:
      'Set your home time zone, OpenTimestamps sealing, and optional local transcription or embeddings endpoints.',
    warning: 'The server restarts when settings change.',
    allowedStatuses: 'any',
    group: 'Settings',
    visibility: 'enabled',
  }),

  InputSpec.of({
    timezone: Value.text({
      name: 'Home Time Zone',
      description: 'IANA time zone name (e.g. America/New_York) for entry dates and world context.',
      required: true,
      default: defaultTimezone,
      placeholder: 'America/New_York',
    }),
    otsEnabled: Value.toggle({
      name: 'OpenTimestamps Sealing',
      description: 'Seal entries using OpenTimestamps calendars (sends only SHA-256 digests).',
      default: false,
    }),
    transcribeUrl: Value.text({
      name: 'Transcription URL (optional)',
      description: 'OpenAI-compatible transcription endpoint URL (e.g. http://whisper.local:8000/v1/audio/transcriptions).',
      required: false,
      default: null,
      placeholder: 'http://whisper.local:8000/v1/audio/transcriptions',
    }),
    transcribeModel: Value.text({
      name: 'Transcription Model (optional)',
      description: 'Model name sent to the transcription endpoint.',
      required: false,
      default: null,
      placeholder: 'whisper-1',
    }),
    embedUrl: Value.text({
      name: 'Embeddings URL (optional)',
      description: 'OpenAI-compatible embeddings endpoint URL for search by meaning.',
      required: false,
      default: null,
      placeholder: 'http://ollama.local:11434/v1/embeddings',
    }),
    embedModel: Value.text({
      name: 'Embeddings Model (optional)',
      description: 'Embedding model name.',
      required: false,
      default: null,
      placeholder: 'nomic-embed-text',
    }),
    outboundAllowedHosts: Value.text({
      name: 'Outbound Allowed Hosts (optional)',
      description: 'Comma-separated hostnames or CIDRs allowed for admin outbound integrations. Hostnames from the URLs above are included automatically.',
      required: false,
      default: null,
      placeholder: 'whisper.local,ollama.local',
    }),
  }),

  async () => {
    const s = await storeJson.read().once()
    return {
      timezone: s?.timezone || defaultTimezone,
      otsEnabled: s?.otsEnabled ?? false,
      transcribeUrl: s?.transcribeUrl || null,
      transcribeModel: s?.transcribeModel || null,
      embedUrl: s?.embedUrl || null,
      embedModel: s?.embedModel || null,
      outboundAllowedHosts: s?.outboundAllowedHosts || null,
    }
  },

  async ({ effects, input }) => {
    await storeJson.merge(effects, {
      timezone: input.timezone.trim() || defaultTimezone,
      otsEnabled: input.otsEnabled,
      transcribeUrl: (input.transcribeUrl ?? '').trim(),
      transcribeModel: (input.transcribeModel ?? '').trim(),
      embedUrl: (input.embedUrl ?? '').trim(),
      embedModel: (input.embedModel ?? '').trim(),
      outboundAllowedHosts: (input.outboundAllowedHosts ?? '').trim(),
    })
    return null
  },
)
