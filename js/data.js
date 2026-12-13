(function () {
  'use strict';

  var NS = (window.TimeStamp = window.TimeStamp || {});

  var STORAGE_KEY = 'timestamp_archive_user_entries_v1';

  var PEOPLE = {
    arthur: {
      id: 'arthur',
      name: 'Grandpa Arthur',
      shortName: 'Arthur',
      monogram: 'GP',
      relation: 'Grandfather',
      birthYear: 1941,
      color: '#0891b2',
      ringIndex: 0
    },
    clara: {
      id: 'clara',
      name: 'Grandma Clara',
      shortName: 'Clara',
      monogram: 'GM',
      relation: 'Grandmother',
      birthYear: 1943,
      color: '#0e7490',
      ringIndex: 1
    },
    elena: {
      id: 'elena',
      name: 'Mom Elena',
      shortName: 'Elena',
      monogram: 'EL',
      relation: 'Mother',
      birthYear: 1966,
      color: '#0284c7',
      ringIndex: 2
    },
    sam: {
      id: 'sam',
      name: 'Sam',
      shortName: 'Sam',
      monogram: 'SM',
      relation: 'Archivist',
      birthYear: 1995,
      color: '#d97706',
      ringIndex: 3
    }
  };

  var PEOPLE_LIST = [PEOPLE.arthur, PEOPLE.clara, PEOPLE.elena, PEOPLE.sam];

  var WORLD_BY_DATE = {
    '1969-07-20': [
      {
        category: 'Space',
        time: '20:17 UTC',
        headline: "Apollo 11's lunar module Eagle lands in the Sea of Tranquility",
        source: 'Wikipedia Current Events',
        pinned: 'Grandpa Arthur'
      },
      {
        category: 'Broadcast',
        time: '02:56 UTC +1',
        headline: 'Armstrong and Aldrin walk on the Moon, broadcast live on TV',
        source: 'Wikipedia Current Events',
        pinned: null
      },
      {
        category: 'Weather',
        time: 'Hometown · Daily',
        headline: '26°C / 17°C · Warm, humid evening with light high clouds',
        source: 'Open-Meteo Historical Archive',
        pinned: null
      },
      {
        category: 'Music',
        time: 'No. 1 that week',
        headline: '“In the Year 2525,” Zager and Evans',
        source: 'Wikipedia Number-One Singles',
        pinned: null
      }
    ],
    '1969-08-15': [
      {
        category: 'Culture',
        time: '17:07 EST',
        headline: 'Woodstock Music & Art Fair opens on Max Yasgur’s dairy farm in Bethel, NY',
        source: 'Wikipedia Current Events',
        pinned: null
      },
      {
        category: 'Weather',
        time: 'Northeast · Daily',
        headline: '22°C / 15°C · Heavy late-afternoon rain showers',
        source: 'Open-Meteo Historical Archive',
        pinned: 'Grandma Clara'
      },
      {
        category: 'Music',
        time: 'No. 1 that week',
        headline: '“Honky Tonk Women,” The Rolling Stones',
        source: 'Wikipedia Number-One Singles',
        pinned: null
      }
    ],
    '1984-07-14': [
      {
        category: 'Science',
        time: '12:00 UTC',
        headline: 'Ice core researchers announce new atmospheric CO₂ timeline from Vostok Station',
        source: 'Wikipedia 1984 Archive',
        pinned: null
      },
      {
        category: 'Weather',
        time: 'Maine Coast · Daily',
        headline: '21°C / 13°C · Clear salt breeze, calm swells along Pemaquid Point',
        source: 'Open-Meteo Historical Archive',
        pinned: 'Mom Elena'
      },
      {
        category: 'Music',
        time: 'No. 1 that week',
        headline: '“When Doves Cry,” Prince',
        source: 'Wikipedia Number-One Singles',
        pinned: null
      }
    ],
    '1989-11-09': [
      {
        category: 'World',
        time: '18:53 CET',
        headline: 'East German officials announce border crossings open; crowds gather at Berlin Wall',
        source: 'Wikipedia Current Events',
        pinned: 'Mom Elena'
      },
      {
        category: 'Economy',
        time: 'Close',
        headline: 'Deutsche Mark rallies as European markets react to overnight Berlin dispatches',
        source: 'Historical Market Index',
        pinned: null
      },
      {
        category: 'Weather',
        time: 'Berlin / Home',
        headline: '8°C / 3°C · Crisp autumn air under clear night skies',
        source: 'Open-Meteo Historical Archive',
        pinned: null
      },
      {
        category: 'Music',
        time: 'No. 1 that week',
        headline: '“Listen to Your Heart,” Roxette',
        source: 'Wikipedia Number-One Singles',
        pinned: null
      }
    ],
    '1999-12-31': [
      {
        category: 'Tech',
        time: '23:59 UTC',
        headline: 'Global Y2K rollover passes across Pacific and European grids without major failure',
        source: 'Wikipedia Current Events',
        pinned: 'Sam'
      },
      {
        category: 'Culture',
        time: '23:00 EST',
        headline: 'Millennium Eve gatherings broadcast live from 24 time zones worldwide',
        source: 'Wikipedia Current Events',
        pinned: null
      },
      {
        category: 'Weather',
        time: 'Home · Midnight',
        headline: '-1°C / -6°C · Dry frost, crisp stars, light snow on porch rails',
        source: 'Open-Meteo Historical Archive',
        pinned: null
      },
      {
        category: 'Music',
        time: 'No. 1 that week',
        headline: '“Smooth,” Santana featuring Rob Thomas',
        source: 'Wikipedia Number-One Singles',
        pinned: null
      }
    ],
    '2012-06-06': [
      {
        category: 'Astronomy',
        time: '04:49 UTC',
        headline: 'Transit of Venus crosses the solar disc; next alignment will not occur until 2117',
        source: 'Wikipedia Current Events',
        pinned: 'Sam'
      },
      {
        category: 'Tech',
        time: '00:01 UTC',
        headline: 'World IPv6 Launch permanently enables next-generation internet addressing',
        source: 'Wikipedia Current Events',
        pinned: null
      },
      {
        category: 'Weather',
        time: 'Home · Afternoon',
        headline: '24°C / 14°C · Clear blue sky ideal for pinhole solar projection',
        source: 'Open-Meteo Historical Archive',
        pinned: null
      }
    ],
    '2026-12-12': [
      {
        category: 'Archive',
        time: '20:55 UTC',
        headline: 'TimeStamp local archive initialized: multi-generational family timeline online',
        source: 'Local Archive Node',
        pinned: 'Sam'
      },
      {
        category: 'Markets',
        time: '20:00 UTC',
        headline: 'OpenTimestamps Bitcoin anchor block verified for family archive root',
        source: 'Bitcoin Ledger Snapshot',
        pinned: null
      },
      {
        category: 'Weather',
        time: 'Home · Evening',
        headline: '4°C / -2°C · Still winter air, thin silver clouds over the ridge',
        source: 'Open-Meteo Live Feed',
        pinned: null
      }
    ]
  };

  var INITIAL_ENTRIES = [
    {
      id: 'ent-1969-arthur-voice',
      code: 'ARC-1969.201-A',
      type: 'voice',
      personId: 'arthur',
      title: 'The night of the landing',
      dateAbout: '1969-07-20',
      dateDisplay: 'Sun 20 Jul 1969',
      fuzzyLabel: null,
      recordedUtc: '2026-03-03 19:42 UTC',
      timezone: 'America/New_York (EST)',
      visibility: 'Family',
      sharedEventId: 'evt-apollo11',
      sharedEventTitle: 'Apollo 11 Moon Landing',
      tags: ['apollo-11', 'living-room', 'television', 'moon'],
      durationSec: 38,
      transcript:
        "Ours had gone fuzzy, so we crowded around the neighbors' set. When Armstrong came down that ladder your grandmother grabbed my arm, and nobody in that room said a word for a long time. You could hear the crickets outside through the screen door while the whole world held its breath.",
      caption: 'Grandpa Arthur remembers the neighborhood gathering in front of the Zenith console.',
      photoArtId: null,
      photoDataUrl: null,
      videoTheme: null,
      location: 'Oak Ridge Living Room',
      cameraMeta: 'Recorded on desktop condenser mic · 48kHz FLAC',
      otsHash: '8a4f2c91e7b03d14...92f1a0c4 · BTC #938,412',
      exportPath: 'entries/1969/1969-07-20_arthur_the-night-of-the-landing/'
    },
    {
      id: 'ent-1969-clara-letter',
      code: 'ARC-1969.202-B',
      type: 'letter',
      personId: 'clara',
      title: 'Letter to my sister Ruth',
      dateAbout: '1969-07-21',
      dateDisplay: 'Mon 21 Jul 1969',
      fuzzyLabel: null,
      recordedUtc: '2025-11-18 14:10 UTC',
      timezone: 'America/New_York (EST)',
      visibility: 'Family',
      sharedEventId: 'evt-apollo11',
      sharedEventTitle: 'Apollo 11 Moon Landing',
      tags: ['apollo-11', 'letter', 'family', 'ink'],
      durationSec: 0,
      transcript:
        'Dear Ruth — We stayed awake past midnight watching two men step onto dust no human had ever touched. Arthur poured cold lemonade in jelly jars and the neighbors brought lawn chairs into their parlor. Even little Elena woke up in her flannel sleeper and pointed straight at the silver screen.',
      caption: 'Handwritten airmail sheet scanned and transcribed from Grandma Clara’s cedar box.',
      photoArtId: null,
      photoDataUrl: null,
      videoTheme: null,
      location: 'Oak Ridge Kitchen Table',
      cameraMeta: '600 DPI flatbed scan · OCR verified',
      otsHash: '3d91b7c2f0184a55...77e4c1d2 · BTC #924,109',
      exportPath: 'entries/1969/1969-07-21_clara_letter-to-ruth/'
    },
    {
      id: 'ent-1969-arthur-photo',
      code: 'ARC-1969.201-P',
      type: 'photo',
      personId: 'arthur',
      title: 'Zenith broadcast frame, 10:56 PM',
      dateAbout: '1969-07-20',
      dateDisplay: 'Sun 20 Jul 1969',
      fuzzyLabel: null,
      recordedUtc: '2025-11-19 10:05 UTC',
      timezone: 'America/New_York (EST)',
      visibility: 'Family',
      sharedEventId: 'evt-apollo11',
      sharedEventTitle: 'Apollo 11 Moon Landing',
      tags: ['apollo-11', 'polaroid', 'television'],
      durationSec: 0,
      transcript:
        'Arthur braced his Kodak Instamatic on the arm of the sofa without flash so the cathode tube glow would register on Ektachrome film. The ghostly ladder silhouette sat right above the rabbit ears.',
      caption: '35mm Ektachrome slide captured off the neighbors’ glowing black-and-white CRT.',
      photoArtId: 'lunar-tv',
      photoDataUrl: null,
      videoTheme: null,
      location: 'Oak Ridge Parlor',
      cameraMeta: 'Kodak Instamatic 404 · Ektachrome 64 · 1/15s',
      otsHash: '6b10e4a9c3219f08...41b2a8e9 · BTC #924,200',
      exportPath: 'entries/1969/1969-07-20_arthur_zenith-broadcast/'
    },
    {
      id: 'ent-1969-clara-photo',
      code: 'ARC-1969.227-P',
      type: 'photo',
      personId: 'clara',
      title: 'Rain on the screened porch',
      dateAbout: '1969-08-15',
      dateDisplay: 'Fri 15 Aug 1969',
      fuzzyLabel: 'Mid-August 1969',
      recordedUtc: '2025-11-22 18:14 UTC',
      timezone: 'America/New_York (EDT)',
      visibility: 'Family',
      sharedEventId: null,
      sharedEventTitle: null,
      tags: ['summer', 'porch', 'rain', '1969'],
      durationSec: 0,
      transcript:
        'A warm August downpour trapped us indoors all afternoon. Radio reports from Bethel talked about half a million kids stuck in the mud while Arthur fixed the porch screen latch with copper wire.',
      caption: 'Soft afternoon rain through yellow porch screen mesh, August 1969.',
      photoArtId: 'rainy-porch',
      photoDataUrl: null,
      videoTheme: null,
      location: 'Oak Ridge Back Porch',
      cameraMeta: '35mm Kodacolor-X · 50mm f/2.8',
      otsHash: '5e29d1c0a8410b72...18cc7021 · BTC #924,611',
      exportPath: 'entries/1969/1969-08-15_clara_rainy-porch/'
    },
    {
      id: 'ent-1984-elena-photo',
      code: 'ARC-1984.196-P',
      type: 'photo',
      personId: 'elena',
      title: 'Salt fog at Pemaquid Point',
      dateAbout: '1984-07-14',
      dateDisplay: 'Sat 14 Jul 1984',
      fuzzyLabel: null,
      recordedUtc: '2026-01-09 16:30 UTC',
      timezone: 'America/New_York (EDT)',
      visibility: 'Family',
      sharedEventId: 'evt-coast84',
      sharedEventTitle: 'Maine Coast Road Trip',
      tags: ['maine', 'lighthouse', 'ocean', 'summer'],
      durationSec: 0,
      transcript:
        'My first roll of film with Grandpa Arthur’s rangefinder. We climbed down the granite ledges before noon while the foghorn kept repeating every twelve seconds.',
      caption: 'Whitewashed lighthouse tower emerging above striped coastal granite.',
      photoArtId: 'lighthouse',
      photoDataUrl: null,
      videoTheme: null,
      location: 'Bristol, Maine',
      cameraMeta: 'Canon Canonet QL17 · Kodak Gold 200',
      otsHash: '7f11a2e4b904c312...89ab012f · BTC #931,044',
      exportPath: 'entries/1984/1984-07-14_elena_pemaquid-point/'
    },
    {
      id: 'ent-1984-arthur-video',
      code: 'ARC-1984.196-V',
      type: 'video',
      personId: 'arthur',
      title: 'Super-8 reel: Pemaquid ledges',
      dateAbout: '1984-07-14',
      dateDisplay: 'Sat 14 Jul 1984',
      fuzzyLabel: null,
      recordedUtc: '2026-01-10 11:20 UTC',
      timezone: 'America/New_York (EDT)',
      visibility: 'Family',
      sharedEventId: 'evt-coast84',
      sharedEventTitle: 'Maine Coast Road Trip',
      tags: ['super8', 'lighthouse', 'maine'],
      durationSec: 26,
      transcript:
        'Elena stands near the tide pool holding her red canvas camera bag while the lighthouse beam sweeps through the noon mist. You can see Clara waving from the stone wall by the bell house.',
      caption: 'Digitized 18fps Kodachrome Super-8 reel with newly narrated soundtrack.',
      photoArtId: null,
      photoDataUrl: null,
      videoTheme: 'lighthouse',
      location: 'Pemaquid Point, Maine',
      cameraMeta: 'Bell & Howell Super-8 · 2K overscan MP4',
      otsHash: '22ac9e08d114f661...44bd910c · BTC #931,190',
      exportPath: 'entries/1984/1984-07-14_arthur_super8-pemaquid/'
    },
    {
      id: 'ent-1984-clara-voice',
      code: 'ARC-1984.197-A',
      type: 'voice',
      personId: 'clara',
      title: 'Chowder shack after the rain',
      dateAbout: '1984-07-15',
      dateDisplay: 'Sun 15 Jul 1984',
      fuzzyLabel: null,
      recordedUtc: '2026-01-10 11:45 UTC',
      timezone: 'America/New_York (EDT)',
      visibility: 'Family',
      sharedEventId: 'evt-coast84',
      sharedEventTitle: 'Maine Coast Road Trip',
      tags: ['maine', 'dinner', 'story'],
      durationSec: 29,
      transcript:
        'We had sand in our sneakers and salt dried on the windshield of the blue station wagon. The harbor diner only had paper bowls left, and Elena insisted it was the best supper of her entire eighteen years.',
      caption: 'Clara recalling the drive back from Boothbay in the blue station wagon.',
      photoArtId: null,
      photoDataUrl: null,
      videoTheme: null,
      location: 'Boothbay Harbor, Maine',
      cameraMeta: 'Kitchen table voice memo · Opus 128kbps',
      otsHash: '49fa02b8e317a994...10cd8832 · BTC #931,195',
      exportPath: 'entries/1984/1984-07-15_clara_chowder-shack/'
    },
    {
      id: 'ent-1989-elena-letter',
      code: 'ARC-1989.313-B',
      type: 'letter',
      personId: 'elena',
      title: 'Dorm hallway radio at 2 AM',
      dateAbout: '1989-11-09',
      dateDisplay: 'Thu 9 Nov 1989',
      fuzzyLabel: null,
      recordedUtc: '2026-02-02 22:15 UTC',
      timezone: 'America/Chicago (CST)',
      visibility: 'Family',
      sharedEventId: 'evt-berlin89',
      sharedEventTitle: 'Fall of the Berlin Wall',
      tags: ['berlin-wall', 'college', 'journal'],
      durationSec: 0,
      transcript:
        'Someone rolled a 13-inch Sony Trinitron into the third-floor lounge and everybody stopped studying for organic chemistry. Watching strangers hand flowers and hammers up onto concrete blocks made the whole twentieth century suddenly feel unbolted.',
      caption: 'College spiral notebook entry copied verbatim with original ink sketches.',
      photoArtId: null,
      photoDataUrl: null,
      videoTheme: null,
      location: 'North Hall Lounge, Madison',
      cameraMeta: 'Spiral notebook archive · UTF-8 Markdown',
      otsHash: '1c77e3d0a5298f44...92aa110e · BTC #934,882',
      exportPath: 'entries/1989/1989-11-09_elena_dorm-hallway/'
    },
    {
      id: 'ent-1989-arthur-voice',
      code: 'ARC-1989.314-A',
      type: 'voice',
      personId: 'arthur',
      title: 'Morning coffee & newspaper fold',
      dateAbout: '1989-11-10',
      dateDisplay: 'Fri 10 Nov 1989',
      fuzzyLabel: null,
      recordedUtc: '2026-02-04 15:02 UTC',
      timezone: 'America/New_York (EST)',
      visibility: 'Family',
      sharedEventId: 'evt-berlin89',
      sharedEventTitle: 'Fall of the Berlin Wall',
      tags: ['berlin-wall', 'newspaper', 'morning'],
      durationSec: 24,
      transcript:
        'I folded the morning paper twice before I realized I had read the same headline three times over. Never thought in my lifetime I would see people dancing along the top of that wall without a shot fired.',
      caption: 'Arthur reflects on seeing the front-page photograph at breakfast.',
      photoArtId: null,
      photoDataUrl: null,
      videoTheme: null,
      location: 'Oak Ridge Kitchen',
      cameraMeta: 'Desktop recorder · 48kHz WAV',
      otsHash: '88ce19f2b0034d19...67ef4410 · BTC #935,010',
      exportPath: 'entries/1989/1989-11-10_arthur_morning-paper/'
    },
    {
      id: 'ent-1999-sam-photo',
      code: 'ARC-1999.365-P',
      type: 'photo',
      personId: 'sam',
      title: 'Sparklers before Y2K midnight',
      dateAbout: '1999-12-31',
      dateDisplay: 'Fri 31 Dec 1999',
      fuzzyLabel: null,
      recordedUtc: '2026-03-14 02:11 UTC',
      timezone: 'America/New_York (EST)',
      visibility: 'Family',
      sharedEventId: 'evt-y2k',
      sharedEventTitle: 'Millennium Rollover (Y2K)',
      tags: ['y2k', 'sparklers', 'snow', 'childhood'],
      durationSec: 0,
      transcript:
        'I was four and convinced the toaster was going to turn off at midnight. Elena handed me two wire sparklers in the driveway snow while Arthur tested the breaker panel flashlight.',
      caption: 'Disposable 35mm flash snapshot on the front steps at 11:55 PM.',
      photoArtId: 'y2k-sparklers',
      photoDataUrl: null,
      videoTheme: null,
      location: 'Maple Street Front Porch',
      cameraMeta: 'Kodak FunSaver 800 · scanned print',
      otsHash: 'ab4419c7d2081e30...51cc830a · BTC #939,204',
      exportPath: 'entries/1999/1999-12-31_sam_sparklers/'
    },
    {
      id: 'ent-1999-elena-video',
      code: 'ARC-1999.365-V',
      type: 'video',
      personId: 'elena',
      title: 'Hi8 tape: kitchen clock countdown',
      dateAbout: '1999-12-31',
      dateDisplay: 'Fri 31 Dec 1999',
      fuzzyLabel: null,
      recordedUtc: '2026-03-14 02:40 UTC',
      timezone: 'America/New_York (EST)',
      visibility: 'Family',
      sharedEventId: 'evt-y2k',
      sharedEventTitle: 'Millennium Rollover (Y2K)',
      tags: ['y2k', 'hi8', 'countdown', 'video'],
      durationSec: 32,
      transcript:
        'Ten seconds to midnight! Everyone watch the microwave clock and the streetlights outside. Three, two, one — happy 2000! Nothing blinked, the kettle stayed warm, and Sam cheered for the toaster.',
      caption: 'Sony Handycam Hi8 tape transferred lossless and transcoded to archival MP4.',
      photoArtId: null,
      photoDataUrl: null,
      videoTheme: 'y2k',
      location: 'Maple Street Kitchen',
      cameraMeta: 'Sony CCD-TRV66 Hi8 · H.264 + AAC',
      otsHash: 'd903f12b7c84e512...09ab12ef · BTC #939,211',
      exportPath: 'entries/1999/1999-12-31_elena_hi8-countdown/'
    },
    {
      id: 'ent-2012-sam-photo',
      code: 'ARC-2012.158-P',
      type: 'photo',
      personId: 'sam',
      title: 'Transit of Venus through cardboard',
      dateAbout: '2012-06-06',
      dateDisplay: 'Wed 6 Jun 2012',
      fuzzyLabel: null,
      recordedUtc: '2026-04-01 19:15 UTC',
      timezone: 'America/New_York (EDT)',
      visibility: 'Family',
      sharedEventId: null,
      sharedEventTitle: null,
      tags: ['astronomy', 'venus', 'binoculars', 'summer'],
      durationSec: 0,
      transcript:
        'We taped a pair of Grandpa Arthur’s field binoculars onto a tripod and projected the sun onto white poster board. One tiny black bead sliding across the solar disc — we calculated we would be 122 years old for the next one.',
      caption: 'Pinhole-binocular solar projection on matte white poster board.',
      photoArtId: 'venus-transit',
      photoDataUrl: null,
      videoTheme: null,
      location: 'High School Athletic Field',
      cameraMeta: 'Nikon D3100 · 35mm f/1.8',
      otsHash: '4c20d8f19a77e013...76de204b · BTC #941,008',
      exportPath: 'entries/2012/2012-06-06_sam_transit-of-venus/'
    },
    {
      id: 'ent-2012-elena-voice',
      code: 'ARC-2012.230-A',
      type: 'voice',
      personId: 'elena',
      title: 'Packing boxes before college move-in',
      dateAbout: '2012-08-17',
      dateDisplay: 'Fri 17 Aug 2012',
      fuzzyLabel: 'Late August 2012',
      recordedUtc: '2026-04-05 17:30 UTC',
      timezone: 'America/New_York (EDT)',
      visibility: 'Private',
      sharedEventId: null,
      sharedEventTitle: null,
      tags: ['college', 'family', 'milestone'],
      durationSec: 22,
      transcript:
        'The hallway is stacked waist-high with milk crates and coiled ethernet cables. I kept quiet in the car so Sam would not catch me blinking back tears before the turnpike ramp.',
      caption: 'Private parent voice reflection anchored to August 2012.',
      photoArtId: null,
      photoDataUrl: null,
      videoTheme: null,
      location: 'Maple Street Driveway',
      cameraMeta: 'Voice memo · encrypted server disk',
      otsHash: '0f91c2b84e102a77...33bc9011 · BTC #941,490',
      exportPath: 'entries/2012/2012-08-17_elena_packing-boxes/'
    },
    {
      id: 'ent-2026-sam-video',
      code: 'ARC-2026.346-V',
      type: 'video',
      personId: 'sam',
      title: 'Chamber test 01: Recordist pedestal',
      dateAbout: '2026-12-12',
      dateDisplay: 'Sat 12 Dec 2026',
      fuzzyLabel: null,
      recordedUtc: '2026-12-12 20:18 UTC',
      timezone: 'America/New_York (EST)',
      visibility: 'Family',
      sharedEventId: 'evt-archive26',
      sharedEventTitle: 'TimeStamp Archive Launch',
      tags: ['archive', 'fringe', 'recording-room', 'launch'],
      durationSec: 34,
      transcript:
        'First live recording straight into the family archive chamber. If someone opens this cube fifty winters from now, every voice, photograph, and headline from our century is still sitting here in plain files.',
      caption: 'Live desktop camera capture testing WhisperX alignment and holographic rings.',
      photoArtId: null,
      photoDataUrl: null,
      videoTheme: 'studio',
      location: 'Home Studio Node 01',
      cameraMeta: '1080p Archival MP4 · H.264 + AAC',
      otsHash: 'c7e19b40f2a881d3...55e901ac · BTC #961,802',
      exportPath: 'entries/2026/2026-12-12_sam_chamber-test-01/'
    },
    {
      id: 'ent-2026-arthur-voice',
      code: 'ARC-2026.346-A',
      type: 'voice',
      personId: 'arthur',
      title: 'Note to whoever opens this in 2076',
      dateAbout: '2026-12-12',
      dateDisplay: 'Sat 12 Dec 2026',
      fuzzyLabel: null,
      recordedUtc: '2026-12-12 20:32 UTC',
      timezone: 'America/New_York (EST)',
      visibility: 'After Death',
      sharedEventId: 'evt-archive26',
      sharedEventTitle: 'TimeStamp Archive Launch',
      tags: ['future', 'after-death', 'family', 'legacy'],
      durationSec: 27,
      transcript:
        'Do not mistake quiet days for unimportant ones. The best afternoons I ever had were ordinary Tuesdays when everybody stayed for one more cup of tea before heading home.',
      caption: 'Time-locked legacy recording scheduled for release to future generations.',
      photoArtId: null,
      photoDataUrl: null,
      videoTheme: null,
      location: 'Oak Ridge Study',
      cameraMeta: '48kHz FLAC · OpenTimestamps anchored',
      otsHash: 'e4110a92d8f730b6...12fa089c · BTC #961,804',
      exportPath: 'entries/2026/2026-12-12_arthur_note-to-2076/'
    },
    {
      id: 'ent-2026-clara-photo',
      code: 'ARC-2026.346-P',
      type: 'photo',
      personId: 'clara',
      title: 'Cedar recipe box & index cards',
      dateAbout: '2026-12-12',
      dateDisplay: 'Sat 12 Dec 2026',
      fuzzyLabel: null,
      recordedUtc: '2026-12-12 20:41 UTC',
      timezone: 'America/New_York (EST)',
      visibility: 'Family',
      sharedEventId: 'evt-archive26',
      sharedEventTitle: 'TimeStamp Archive Launch',
      tags: ['recipes', 'handwriting', 'archive'],
      durationSec: 0,
      transcript:
        'Brought out the cedar recipe box so Sam can scan the margin notes from three generations of Sunday dinners before the pencil ink fades any further.',
      caption: 'Digitized archive plate of handwritten index cards under studio light.',
      photoArtId: 'cedar-box',
      photoDataUrl: null,
      videoTheme: null,
      location: 'Oak Ridge Kitchen',
      cameraMeta: 'Fuji X-T5 · 35mm f/2 · RAW + PNG',
      otsHash: '99d04e21a3b7c812...44ef9102 · BTC #961,806',
      exportPath: 'entries/2026/2026-12-12_clara_cedar-recipe-box/'
    }
  ];

  function renderPhotoArt(artId, title, dateDisplay) {
    var safeTitle = escapeXml(title || 'Archival Plate');
    var safeDate = escapeXml(dateDisplay || '');
    switch (artId) {
      case 'lunar-tv':
        return (
          '<svg viewBox="0 0 320 200" class="art-svg" role="img" aria-label="' + safeTitle + '">' +
          '<defs>' +
          '<radialGradient id="crtGlow" cx="50%" cy="48%" r="54%"><stop offset="0%" stop-color="#e0f9ff"/><stop offset="55%" stop-color="#67e8f9" stop-opacity=".42"/><stop offset="100%" stop-color="#0d232b"/></radialGradient>' +
          '<linearGradient id="woodCab" x1="0" y1="0" x2="1" y2="1"><stop offset="0%" stop-color="#5a3f2e"/><stop offset="100%" stop-color="#2c1d14"/></linearGradient>' +
          '</defs>' +
          '<rect width="320" height="200" fill="#162127"/>' +
          '<ellipse cx="160" cy="100" rx="145" ry="90" fill="#22d3ee" opacity=".12"/>' +
          '<line x1="128" y1="36" x2="96" y2="6" stroke="#8fa6b0" stroke-width="2"/>' +
          '<line x1="192" y1="36" x2="226" y2="8" stroke="#8fa6b0" stroke-width="2"/>' +
          '<rect x="52" y="34" width="216" height="140" rx="14" fill="url(#woodCab)" stroke="#7c5d49" stroke-width="2"/>' +
          '<rect x="68" y="48" width="146" height="112" rx="18" fill="url(#crtGlow)" stroke="#94a3b8" stroke-width="2"/>' +
          '<circle cx="141" cy="100" r="46" fill="#0f252d" opacity=".2"/>' +
          '<path d="M84 134 Q142 120 198 138 L198 158 L84 158 Z" fill="#1f3b45" opacity=".75"/>' +
          '<line x1="138" y1="74" x2="132" y2="136" stroke="#ffffff" stroke-width="3" opacity=".85"/>' +
          '<line x1="150" y1="76" x2="144" y2="136" stroke="#ffffff" stroke-width="3" opacity=".85"/>' +
          '<line x1="136" y1="90" x2="148" y2="90" stroke="#ffffff" stroke-width="2"/><line x1="135" y1="104" x2="147" y2="104" stroke="#ffffff" stroke-width="2"/><line x1="134" y1="118" x2="146" y2="118" stroke="#ffffff" stroke-width="2"/>' +
          '<circle cx="122" cy="96" r="7" fill="#ffffff" opacity=".92"/><rect x="117" y="103" width="10" height="17" rx="3" fill="#ffffff" opacity=".88"/>' +
          '<rect x="226" y="54" width="28" height="96" rx="4" fill="#1e293b"/>' +
          '<circle cx="240" cy="74" r="8" fill="#cbd5e1"/><circle cx="240" cy="100" r="8" fill="#cbd5e1"/>' +
          '<rect x="230" y="122" width="20" height="20" rx="2" fill="#334155"/>' +
          '<rect x="68" y="48" width="146" height="112" rx="18" fill="none" stroke="#22d3ee" stroke-opacity=".35"/>' +
          '<text x="16" y="190" font-family="JetBrains Mono, monospace" font-size="8" fill="#94d8e5" opacity=".85">EKTACHROME · ' + safeDate + '</text>' +
          '</svg>'
        );
      case 'rainy-porch':
        return (
          '<svg viewBox="0 0 320 200" class="art-svg" role="img" aria-label="' + safeTitle + '">' +
          '<defs>' +
          '<linearGradient id="rainSky" x1="0" y1="0" x2="0" y2="1"><stop offset="0%" stop-color="#87a6b1"/><stop offset="100%" stop-color="#d2e2e6"/></linearGradient>' +
          '</defs>' +
          '<rect width="320" height="200" fill="url(#rainSky)"/>' +
          '<path d="M0 135 Q90 112 180 128 T320 122 L320 200 L0 200 Z" fill="#46685b" opacity=".55"/>' +
          '<path d="M0 152 Q120 138 220 150 T320 144 L320 200 L0 200 Z" fill="#2f4d43" opacity=".75"/>' +
          '<g stroke="#ffffff" stroke-opacity=".55" stroke-width="1.2">' +
          '<line x1="40" y1="18" x2="28" y2="54"/><line x1="92" y1="10" x2="80" y2="48"/><line x1="148" y1="24" x2="136" y2="62"/>' +
          '<line x1="204" y1="14" x2="192" y2="52"/><line x1="262" y1="22" x2="250" y2="60"/><line x1="66" y1="74" x2="54" y2="112"/>' +
          '<line x1="176" y1="80" x2="164" y2="118"/><line x1="240" y1="70" x2="228" y2="108"/>' +
          '</g>' +
          '<rect x="14" y="14" width="292" height="172" fill="none" stroke="#4a3f35" stroke-width="10"/>' +
          '<line x1="160" y1="14" x2="160" y2="186" stroke="#4a3f35" stroke-width="5"/>' +
          '<line x1="14" y1="112" x2="306" y2="112" stroke="#4a3f35" stroke-width="4"/>' +
          '<circle cx="242" cy="148" r="14" fill="#d97706" opacity=".82"/><ellipse cx="242" cy="148" rx="22" ry="6" fill="#fde68a" opacity=".25"/>' +
          '<text x="24" y="178" font-family="JetBrains Mono, monospace" font-size="8" fill="#e2f4f7">KODACOLOR-X · ' + safeDate + '</text>' +
          '</svg>'
        );
      case 'lighthouse':
        return (
          '<svg viewBox="0 0 320 200" class="art-svg" role="img" aria-label="' + safeTitle + '">' +
          '<defs>' +
          '<linearGradient id="coastSky" x1="0" y1="0" x2="0" y2="1"><stop offset="0%" stop-color="#bae6fd"/><stop offset="65%" stop-color="#e0f2fe"/><stop offset="100%" stop-color="#f8fafc"/></linearGradient>' +
          '<linearGradient id="beam" x1="0" y1="0" x2="1" y2="0"><stop offset="0%" stop-color="#22d3ee" stop-opacity=".55"/><stop offset="100%" stop-color="#22d3ee" stop-opacity="0"/></linearGradient>' +
          '</defs>' +
          '<rect width="320" height="200" fill="url(#coastSky)"/>' +
          '<rect x="0" y="124" width="320" height="76" fill="#0e7490" opacity=".28"/>' +
          '<polygon points="154,54 320,26 320,86" fill="url(#beam)"/>' +
          '<path d="M0 166 L68 144 L145 152 L212 138 L272 158 L320 150 L320 200 L0 200 Z" fill="#475569"/>' +
          '<path d="M0 178 L95 162 L190 174 L270 164 L320 172 L320 200 L0 200 Z" fill="#334155"/>' +
          '<polygon points="134,142 140,66 164,66 170,142" fill="#f8fafc" stroke="#cbd5e1" stroke-width="1.5"/>' +
          '<rect x="137" y="52" width="30" height="14" fill="#1e293b"/>' +
          '<circle cx="152" cy="59" r="5" fill="#67e8f9"/>' +
          '<polygon points="134,52 152,36 170,52" fill="#0f172a"/>' +
          '<rect x="174" y="110" width="44" height="32" fill="#ffffff" stroke="#cbd5e1"/>' +
          '<polygon points="170,110 196,92 222,110" fill="#991b1b"/>' +
          '<text x="16" y="190" font-family="JetBrains Mono, monospace" font-size="8" fill="#e2e8f0">GOLD 200 · ' + safeDate + '</text>' +
          '</svg>'
        );
      case 'y2k-sparklers':
        return (
          '<svg viewBox="0 0 320 200" class="art-svg" role="img" aria-label="' + safeTitle + '">' +
          '<defs>' +
          '<radialGradient id="spark1" cx="50%" cy="50%" r="50%"><stop offset="0%" stop-color="#ffffff"/><stop offset="40%" stop-color="#fde047"/><stop offset="100%" stop-color="#f59e0b" stop-opacity="0"/></radialGradient>' +
          '</defs>' +
          '<rect width="320" height="200" fill="#0f172a"/>' +
          '<rect x="0" y="148" width="320" height="52" fill="#cbd5e1" opacity=".22"/>' +
          '<circle cx="64" cy="36" r="1.5" fill="#fff"/><circle cx="122" cy="24" r="1.2" fill="#fff"/><circle cx="248" cy="40" r="1.5" fill="#fff"/><circle cx="288" cy="22" r="1" fill="#fff"/>' +
          '<circle cx="116" cy="96" r="38" fill="url(#spark1)"/>' +
          '<circle cx="204" cy="90" r="36" fill="url(#spark1)"/>' +
          '<g stroke="#fef08a" stroke-width="1.3" stroke-linecap="round">' +
          '<line x1="116" y1="96" x2="88" y2="74"/><line x1="116" y1="96" x2="144" y2="72"/><line x1="116" y1="96" x2="86" y2="112"/><line x1="116" y1="96" x2="140" y2="118"/>' +
          '<line x1="204" y1="90" x2="180" y2="66"/><line x1="204" y1="90" x2="232" y2="68"/><line x1="204" y1="90" x2="176" y2="108"/><line x1="204" y1="90" x2="230" y2="114"/>' +
          '</g>' +
          '<line x1="116" y1="96" x2="132" y2="150" stroke="#94a3b8" stroke-width="2"/>' +
          '<line x1="204" y1="90" x2="190" y2="150" stroke="#94a3b8" stroke-width="2"/>' +
          '<text x="16" y="188" font-family="JetBrains Mono, monospace" font-size="8" fill="#67e8f9">23:55 EST · ' + safeDate + '</text>' +
          '</svg>'
        );
      case 'venus-transit':
        return (
          '<svg viewBox="0 0 320 200" class="art-svg" role="img" aria-label="' + safeTitle + '">' +
          '<rect width="320" height="200" fill="#e2e8f0"/>' +
          '<rect x="36" y="20" width="248" height="160" rx="6" fill="#ffffff" stroke="#94a3b8" stroke-width="1.5"/>' +
          '<circle cx="160" cy="100" r="58" fill="#fef08a" stroke="#f59e0b" stroke-width="2"/>' +
          '<circle cx="160" cy="100" r="56" fill="#fde047" opacity=".45"/>' +
          '<circle cx="182" cy="74" r="4.8" fill="#0f172a"/>' +
          '<line x1="116" y1="120" x2="206" y2="56" stroke="#0891b2" stroke-width="1" stroke-dasharray="3 3" opacity=".65"/>' +
          '<text x="50" y="168" font-family="JetBrains Mono, monospace" font-size="8" fill="#475569">SOLAR PROJECTION · VENUS TRANSIT · ' + safeDate + '</text>' +
          '</svg>'
        );
      case 'cedar-box':
      default:
        return (
          '<svg viewBox="0 0 320 200" class="art-svg" role="img" aria-label="' + safeTitle + '">' +
          '<rect width="320" height="200" fill="#f1f5f9"/>' +
          '<rect x="44" y="54" width="232" height="114" rx="8" fill="#9a6b48" stroke="#6d472c" stroke-width="2"/>' +
          '<rect x="54" y="42" width="212" height="24" rx="4" fill="#b7845e" stroke="#6d472c" stroke-width="1.5"/>' +
          '<rect x="68" y="26" width="184" height="50" rx="3" fill="#fffdf7" stroke="#cbd5e1"/>' +
          '<rect x="78" y="34" width="164" height="44" rx="3" fill="#fefcf4" stroke="#94a3b8"/>' +
          '<line x1="90" y1="48" x2="218" y2="48" stroke="#0e7490" stroke-width="1.4" opacity=".65"/>' +
          '<line x1="90" y1="58" x2="202" y2="58" stroke="#64748b" stroke-width="1" opacity=".55"/>' +
          '<line x1="90" y1="68" x2="188" y2="68" stroke="#64748b" stroke-width="1" opacity=".55"/>' +
          '<rect x="134" y="104" width="52" height="22" rx="3" fill="#f8fafc" stroke="#475569"/>' +
          '<text x="160" y="118" text-anchor="middle" font-family="JetBrains Mono, monospace" font-size="8" fill="#0e7490">1964–2026</text>' +
          '<text x="54" y="188" font-family="JetBrains Mono, monospace" font-size="8" fill="#475569">ARCHIVE PLATE · ' + safeDate + '</text>' +
          '</svg>'
        );
    }
  }

  function escapeXml(s) {
    return String(s)
      .replace(/&/g, '&amp;')
      .replace(/</g, '&lt;')
      .replace(/>/g, '&gt;')
      .replace(/"/g, '&quot;');
  }

  function loadUserEntries() {
    try {
      var raw = window.localStorage.getItem(STORAGE_KEY);
      if (!raw) return [];
      var parsed = JSON.parse(raw);
      return Array.isArray(parsed) ? parsed : [];
    } catch (e) {
      return [];
    }
  }

  function saveUserEntries(list) {
    try {
      window.localStorage.setItem(STORAGE_KEY, JSON.stringify(list));
    } catch (e) {
      // Ignore storage quota errors cleanly in restricted environments.
    }
  }

  function loadEntries() {
    var user = loadUserEntries();
    var all = INITIAL_ENTRIES.concat(user);
    all.sort(function (a, b) {
      if (a.dateAbout === b.dateAbout) {
        return a.id < b.id ? -1 : 1;
      }
      return a.dateAbout < b.dateAbout ? -1 : 1;
    });
    return all;
  }

  function addUserEntry(entry) {
    var user = loadUserEntries();
    user.push(entry);
    saveUserEntries(user);
    return loadEntries();
  }

  function hasUserEntries() {
    return loadUserEntries().length > 0;
  }

  function resetDemoEntries() {
    try {
      window.localStorage.removeItem(STORAGE_KEY);
    } catch (e) {
      // Ignore
    }
    return loadEntries();
  }

  function getWorldBundle(dateStr) {
    if (WORLD_BY_DATE[dateStr]) return WORLD_BY_DATE[dateStr];
    var keys = Object.keys(WORLD_BY_DATE).sort();
    var best = keys[0];
    var targetMs = Date.parse(dateStr + 'T00:00:00Z') || 0;
    var bestDiff = Infinity;
    for (var i = 0; i < keys.length; i++) {
      var diff = Math.abs((Date.parse(keys[i] + 'T00:00:00Z') || 0) - targetMs);
      if (diff < bestDiff) {
        bestDiff = diff;
        best = keys[i];
      }
    }
    return WORLD_BY_DATE[best] || [];
  }

  function formatDisplayDate(iso) {
    var d = new Date(iso + 'T12:00:00Z');
    if (isNaN(d.getTime())) return iso;
    return d.toLocaleDateString('en-GB', {
      weekday: 'short',
      day: 'numeric',
      month: 'short',
      year: 'numeric',
      timeZone: 'UTC'
    });
  }

  NS.Data = {
    PEOPLE: PEOPLE,
    PEOPLE_LIST: PEOPLE_LIST,
    WORLD_BY_DATE: WORLD_BY_DATE,
    INITIAL_ENTRIES: INITIAL_ENTRIES,
    renderPhotoArt: renderPhotoArt,
    loadEntries: loadEntries,
    addUserEntry: addUserEntry,
    hasUserEntries: hasUserEntries,
    resetDemoEntries: resetDemoEntries,
    getWorldBundle: getWorldBundle,
    formatDisplayDate: formatDisplayDate
  };
})();
