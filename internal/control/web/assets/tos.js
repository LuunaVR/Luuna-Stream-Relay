'use strict';
// The terms people accept to use the relay. The version is also in the relay itself
// (control.TermsVersion): when the terms change, change both, and everyone has to accept
// the new version before they can carry on.
(function () {
  const TOS = (LSR.TOS = {
    version: '2026-11-26',
    title: 'Terms of Service & Privacy',
    intro: 'Please read this before you ask for access or keep using the relay. Using it means you accept all of it.',
    sections: [
      {
        h: 'What This Is',
        p: [
          'Luuna Stream Relay is a private service run by an individual, not a company, for a small number of people who have been approved. It sits between your streaming software and Twitch to keep a stream online when the connection drops.',
          'It is not made, endorsed or supported by Twitch, OBS or any other company. Their names belong to them.',
        ],
      },
      {
        h: 'Access',
        p: [
          'Nobody has a right to use the relay. Access is given by approval, and it can be refused, limited, suspended or taken away at any time, for any reason or none, without notice.',
        ],
      },
      {
        h: 'Use At Your Own Risk',
        p: [
          'The relay is provided as it is, with no promises of any kind: not that it will work, keep working, be on time, be secure, be free of mistakes, or do what you expect. Streams can drop, lag, lose quality, switch to the wrong picture, end early or not start. Data can be lost.',
          'You are responsible for your stream, your account and what you do with the relay. Do not rely on it for anything you cannot afford to lose, and keep your own backups and your own way to stream without it.',
        ],
      },
      {
        h: 'No Support Or Upkeep',
        p: [
          'There is no promise to fix problems, answer questions, update, improve or keep running any part of the relay, now or later. It can be changed, slowed down, limited, moved, paused or shut down at any time, and features and saved data can be removed.',
        ],
      },
      {
        h: 'No Claims Against The Operator',
        p: [
          'To the fullest extent the law allows, you accept all risk of using the relay and you give up any claim against the person who runs it, and anyone who helped make it, for any loss or harm of any kind: lost viewers, income, subscriptions, followers, clips or data, actions taken by Twitch or anyone else against you or your account, or any other damage, direct or indirect, whatever the cause. You agree not to sue or bring any claim over the relay, to the extent the law lets you agree to that.',
          'If part of this section cannot be enforced where you live, the rest still applies as far as the law allows.',
        ],
      },
      {
        h: 'Your Content And Conduct',
        p: [
          'You are responsible for everything you stream, upload or record through the relay, and you promise you have the right to use it. Do not use the relay to break the law, Twitch\'s rules or anyone\'s rights, to send more than the limits allow, to share your relay key or links, to get around any limit or check, or to harm the relay or anyone using it.',
          'Anything you upload or record can be checked, refused or removed.',
        ],
      },
      {
        h: 'What We Collect And Why',
        p: [
          'To run the relay, keep it secure, find and fix bugs, understand how much it is used, and plan and build future improvements, the relay collects and keeps information. This includes, but is not limited to:',
        ],
        list: [
          'Your Twitch account details when you sign in: your user id, login name, display name and a link to your profile picture.',
          'Your request for access, when you made it, which version of these terms you accepted and when, and the decisions made about it.',
          'Your Twitch connection: a saved, encrypted permission that lets the relay ask Twitch for your stream key when you start a stream. The stream key itself is fetched when needed and is not kept.',
          'Technical details of your streams: when they start and end, how long they run, how much data comes in and goes out, bitrates, frame rates, the encoder settings and tracks your software sends, when the fallback was used, and connection problems and events.',
          'Your settings, and anything you upload or record for your fallback.',
          'Logs of what happens on the relay: sign-ins, actions you take, errors and warnings, with the technical details a server sees, such as network addresses and the type of browser or software.',
          'Counts and totals made from the above.',
        ],
        after: [
          'We never sell your data. It is not shared with anyone except as needed to run the relay (for example with Twitch when you connect your account and when your stream is sent there, and with the companies that provide the servers) or if the law requires it.',
          'This list describes what is collected now. What is collected, why, how it is used and how long it is kept can change at any time, and may be more than is listed here.',
          'You can stop using the relay at any time. You can ask for your data to be deleted, but it may be kept where needed for security, to fix problems or to follow the law.',
        ],
      },
      {
        h: 'Other Companies',
        p: [
          'When you connect your Twitch account or stream to Twitch, Twitch\'s own terms and privacy rules apply to that too. The relay is also run on servers of other companies. None of them are responsible for the relay.',
        ],
      },
      {
        h: 'These Terms Can Change',
        p: [
          'These terms, the relay, its features, its limits and the data it collects can change at any time, without warning. When the terms change you will be asked to accept the new version before you can carry on.',
          'By asking for access, and by continuing to use the relay, you confirm that you have read and understood these terms, that you accept them as they are at that moment, and that you accept any later version when you keep using it. If you do not accept, stop using the relay immediately and do not connect your account.',
        ],
      },
      {
        h: 'Ending',
        p: [
          'You can stop at any time: sign out and disconnect Twitch on the Connections tab. Access can also be ended by the operator at any time. Sections that are meant to last, such as the risk, the claims and the data sections, keep applying afterwards.',
        ],
      },
      {
        h: 'The Rest',
        p: [
          'If any part of these terms is not valid or cannot be enforced, the other parts still apply. These terms are the whole agreement about the relay. Nothing here is legal, financial or technical advice.',
        ],
      },
    ],
  });

  // Draws the terms into an element.
  LSR.renderTerms = function renderTerms(box) {
    const kids = [LSR.h('p', { class: 'terms-intro', text: TOS.intro })];
    for (const s of TOS.sections) {
      kids.push(LSR.h('h4', { text: s.h }));
      for (const t of s.p) kids.push(LSR.h('p', { text: t }));
      if (s.list) kids.push(LSR.h('ul', {}, ...s.list.map((t) => LSR.h('li', { text: t }))));
      for (const t of s.after || []) kids.push(LSR.h('p', { text: t }));
    }
    kids.push(LSR.h('p', { class: 'terms-version muted', text: 'Version ' + TOS.version }));
    box.replaceChildren(...kids);
  };
})();
